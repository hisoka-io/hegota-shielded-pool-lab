// Copyright 2026 The hegota-shielded-pool-lab authors.
// SPDX-License-Identifier: LGPL-3.0-or-later
//
// Command driver8250 measures EIP-8250 keyed-nonce withdrawals from a shielded pool that is its own EIP-8141 frame
// transaction sender, with a real UltraHonk withdraw verifier, inside go-ethereum's consensus and transaction-pool
// code (branch bogota-devnet-2, which implements EIP-8250, imported as a library). Each scenario builds a fresh
// in-memory chain:
//
//	admission: the transaction is offered to a txpool made of geth's legacy pool and frame pool at the chain head,
//	           which applies the EIP-8141 public-mempool policy (validation prefix shape, MAX_VERIFY_GAS 100,000).
//	inclusion: the transaction is placed directly in a block (the path of a builder that accepts it without the
//	           public mempool), and the block is imported through core.BlockChain, which re-executes it.
//
// Nothing is written to disk. Keys are generated per run and discarded.
package main

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/beacon"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/txpool/framepool"
	"github.com/ethereum/go-ethereum/core/txpool/legacypool"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

var (
	verifierAddr = common.HexToAddress("0x00000000000000000000000000000000000b0100")
	delegateAddr = common.HexToAddress("0x00000000000000000000000000000000000b0200")
	// probeAddr holds LabProbe: an outside caller that logs the return or revert data of the call it makes.
	probeAddr = common.HexToAddress("0x00000000000000000000000000000000000b0400")
	labRevert = regexp.MustCompile(`\[lab revert 0x([0-9a-f]*)\]`)
	// delegateRuntime runs as the 0xef0100 recipient's delegate and reads the recipient's own slot 0, set in genesis:
	// 0 accepts ETH (STOP), 1 refuses it (REVERT), 2 burns all gas it is given (a JUMP loop).
	delegateRuntime = common.FromHex("5f5480156015576001146011575b600d565b5f5ffd5b00")
	gwei            = big.NewInt(1_000_000_000)
)

func eth(n int64) *big.Int { return new(big.Int).Mul(big.NewInt(n), big.NewInt(1e18)) }

type fixture struct {
	runtime []byte
	proof   []byte
	pis     [32 * 18]byte
	piList  [][32]byte
}

type lab struct {
	repo     string
	fx       fixture
	poolABI  abi.ABI
	poolCode []byte
	probeABI abi.ABI
	probeRun []byte
	config   *params.ChainConfig
	funder   *ecdsa.PrivateKey
	funderA  common.Address
	out      *json.Encoder
	checks   int
	failed   int
}

func must(err error, what string) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL %s: %v\n", what, err)
		os.Exit(1)
	}
}

func loadFixture(dir string) fixture {
	rt, err := os.ReadFile(filepath.Join(dir, "withdraw.runtime.hex"))
	must(err, "runtime fixture")
	cd, err := os.ReadFile(filepath.Join(dir, "withdraw.calldata.hex"))
	must(err, "calldata fixture")
	call := common.FromHex(strings.TrimSpace(string(cd)))
	// verify(bytes proof, bytes32[] publicInputs): selector, two offsets, then the two tails.
	word := func(off int) int { return int(new(big.Int).SetBytes(call[4+off : 4+off+32]).Int64()) }
	po, pio := word(0), word(32)
	plen, n := word(po), word(pio)
	if n != 18 {
		must(fmt.Errorf("%d public inputs", n), "fixture layout")
	}
	f := fixture{runtime: common.FromHex(strings.TrimSpace(string(rt))), proof: call[4+po+32 : 4+po+32+plen]}
	for i := 0; i < n; i++ {
		var w [32]byte
		copy(w[:], call[4+pio+32+32*i:])
		f.piList = append(f.piList, w)
	}
	return f
}

func (l *lab) pis() [][32]byte { return append([][32]byte{}, l.fx.piList...) }

func (l *lab) recipient() common.Address { return common.BytesToAddress(l.fx.piList[6][12:]) }

func (l *lab) pack(method string, args ...any) []byte {
	b, err := l.poolABI.Pack(method, args...)
	must(err, "pack "+method)
	return b
}

// genesis holds the funder, the verifier runtime, the recipient's delegate and the recipient as an EIP-7702
// 0xef0100 delegated account. bogota-devnet-2 has no EIP-7851 (0xef0101): code with that prefix runs as code, and
// its first byte, 0xef, halts every call. recipientMode sets the recipient's slot 0.
func (l *lab) genesis(recipientMode int64) *core.Genesis {
	storage := map[common.Hash]common.Hash{}
	if recipientMode != 0 {
		storage[common.Hash{}] = common.BigToHash(big.NewInt(recipientMode))
	}
	// The same genesis geth --dev builds (precompiles, the system contracts the forks call), plus the lab accounts.
	g := core.DeveloperGenesisBlock(60_000_000, &l.funderA)
	g.Config = l.config
	g.Alloc[verifierAddr] = types.Account{Code: l.fx.runtime}
	g.Alloc[delegateAddr] = types.Account{Code: delegateRuntime}
	g.Alloc[probeAddr] = types.Account{Code: l.probeRun}
	g.Alloc[l.recipient()] = types.Account{Code: append(append([]byte{}, types.DelegationPrefix...), delegateAddr.Bytes()...), Storage: storage}
	return g
}

// step is one block: its transactions are built against the state at its start.
type step struct {
	name  string
	build func(b *core.BlockGen, pool common.Address) *types.Transaction
	// admit offers the transaction to the txpool first; wantAdmit is "accepted" or a substring of the refusal.
	admit     bool
	wantAdmit string
	// want is the inclusion outcome: "ok" (every frame or the call succeeded), "frame-failed" (included, a frame
	// failed), "reverted" (included, the call reverted) or "invalid:<substring>" (no block can include it).
	want string
	// wantSpent is the nullifier's spent mark after the step: "yes", "no" or "" for no check.
	wantSpent string
	// wantRevert is the custom error that refused the step, decoded from the failing frame's revert data (lab
	// patch, LAB_REVERT_DATA=1) or from LabProbe's log: "Name" matches the error name, "Name(args)" the whole error.
	// A step refused with revert data must name it.
	wantRevert string
	// wantPaid is the recipient's balance gain in wei and wantOwed the pool's owed[recipient] after the step; ""
	// skips the check.
	wantPaid, wantOwed string
}

type outcome struct {
	Scenario       string            `json:"scenario"`
	Step           string            `json:"step"`
	Admission      string            `json:"admission,omitempty"`
	Included       bool              `json:"included"`
	Refusal        string            `json:"refusal,omitempty"`
	Status         uint64            `json:"status"`
	GasUsed        uint64            `json:"gasUsed"`
	Frames         []frameOutcome    `json:"frames,omitempty"`
	Payer          string            `json:"payer,omitempty"`
	Balances       map[string]string `json:"balances,omitempty"`
	Spent          *bool             `json:"nullifierSpent,omitempty"`
	KeySeq         string            `json:"nullifierKeySeq,omitempty"`
	Revert         string            `json:"revert,omitempty"`
	RecipientGain  string            `json:"recipientGain,omitempty"`
	PoolLoss       string            `json:"poolLoss,omitempty"`
	Owed           string            `json:"owed,omitempty"`
	Outcome        string            `json:"outcome"`
	Check          string            `json:"check"`
	TxBytes        int               `json:"txBytes"`
	Intrinsic      uint64            `json:"intrinsicGas,omitempty"`
	Floor          uint64            `json:"floorGas,omitempty"`
	VerifyGasLimit uint64            `json:"verifyPrefixExecutionLimit,omitempty"`

	gain, loss  *big.Int
	payerIsPool bool
}

type frameOutcome struct {
	Index        int    `json:"index"`
	Mode         uint64 `json:"mode"`
	Status       uint64 `json:"status"`
	GasUsed      uint64 `json:"gasUsed"`
	StateGasUsed uint64 `json:"stateGasUsed"`
	GasLimit     uint64 `json:"gasLimit"`
}

// run executes the scenario: each step i is offered to the txpool at the head after steps 0..i-1 (when admit is
// set for it) and then included directly in block i+1. A step whose inclusion fails is recorded and ends the
// scenario; the steps before it stay imported.
func (l *lab) run(scenario string, recipientMode int64, steps []step) {
	genesis := l.genesis(recipientMode)
	engine := beacon.New(ethash.NewFaker())
	poolAddr := crypto.CreateAddress(l.funderA, 0)
	deploy := step{name: "deploy-pool", build: func(b *core.BlockGen, _ common.Address) *types.Transaction {
		args, err := l.poolABI.Pack("", verifierAddr, common.Hash(l.fx.piList[9]))
		must(err, "constructor args")
		return l.legacyTx(b, nil, eth(20), append(append([]byte{}, l.poolCode...), args...), 16_000_000)
	}}
	deploy.want = "ok"
	all := append([]step{deploy}, steps...)
	var built []*types.Block
	var prevPool, prevRecipient *big.Int
	for i := range all {
		var tx *types.Transaction
		var refusal string
		db, blocks, receipts := core.GenerateChainWithGenesis(genesis, engine, i+1, func(n int, b *core.BlockGen) {
			if n < i {
				// replay the earlier steps exactly as they were built
				for _, t := range built[n].Transactions() {
					b.AddTx(t)
				}
				return
			}
			tx = all[i].build(b, poolAddr)
			defer func() {
				if r := recover(); r != nil {
					refusal = fmt.Sprint(r)
				}
			}()
			b.AddTx(tx)
		})
		_ = db
		o := outcome{Scenario: scenario, Step: all[i].name}
		raw, _ := tx.MarshalBinary()
		o.TxBytes = len(raw)
		if tx.Type() == types.FrameTxType {
			o.Intrinsic, _ = types.FrameTxIntrinsicGas(tx.Frames(), tx.FrameSignatures(), *tx.FrameSender(), tx.FrameNonceKeys(), tx.Nonce())
			o.Floor, _ = types.FrameTxFloorGas(tx.Frames(), tx.FrameSignatures(), *tx.FrameSender(), tx.FrameNonceKeys(), tx.Nonce())
			if p, err := framepool.ClassifyPrefix(tx.Frames(), *tx.FrameSender(), tx.FrameSignatures()); err == nil {
				o.VerifyGasLimit = p.ExecutionGas
			}
		}
		if all[i].admit {
			o.Admission = l.admission(genesis, built, tx)
		}
		if refusal != "" {
			o.Refusal = refusal
			if m := labRevert.FindStringSubmatch(refusal); m != nil {
				o.Revert = l.decodeRevert(common.FromHex(m[1]))
			}
			o.Outcome = "invalid"
			l.check(&o, all[i])
			l.emit(o)
			return
		}
		chain := l.importChain(genesis, blocks)
		r := receipts[i][len(receipts[i])-1]
		o.Included, o.Status, o.GasUsed = true, r.Status, r.GasUsed
		if r.Payer != nil {
			o.Payer = r.Payer.Hex()
			o.payerIsPool = *r.Payer == poolAddr
		}
		for _, lg := range r.Logs {
			if lg.Address != probeAddr {
				continue
			}
			vals, err := l.probeABI.Events["Called"].Inputs.Unpack(lg.Data)
			must(err, "probe log")
			o.Revert = "ok"
			if !vals[0].(bool) {
				o.Revert = l.decodeRevert(vals[1].([]byte))
			}
		}
		for j, fr := range r.FrameReceipts {
			o.Frames = append(o.Frames, frameOutcome{Index: j, Mode: tx.Frames()[j].Mode, Status: fr.Status, GasUsed: fr.GasUsed, StateGasUsed: fr.StateGasUsed, GasLimit: tx.Frames()[j].GasLimits.Execution})
		}
		st, err := chain.State()
		must(err, "head state")
		poolBal, recipientBal := st.GetBalance(poolAddr).ToBig(), st.GetBalance(l.recipient()).ToBig()
		o.Balances = map[string]string{"pool": poolBal.String(), "recipient": recipientBal.String()}
		if i > 0 {
			o.gain, o.loss = new(big.Int).Sub(recipientBal, prevRecipient), new(big.Int).Sub(prevPool, poolBal)
			o.RecipientGain, o.PoolLoss = o.gain.String(), o.loss.String()
			owedSlot := crypto.Keccak256Hash(common.LeftPadBytes(l.recipient().Bytes(), 32), common.BigToHash(big.NewInt(2)).Bytes())
			o.Owed = st.GetState(poolAddr, owedSlot).Big().String()
		}
		prevPool, prevRecipient = poolBal, recipientBal
		if i > 0 {
			sp := l.spent(st, poolAddr)
			o.Spent = &sp
			seq := st.GetState(params.NonceManagerAddress, types.FrameTxNonceSlot(poolAddr, l.nullifierKey(st, poolAddr)))
			o.KeySeq = new(big.Int).SetBytes(seq[:]).String()
		}
		o.Outcome = "ok"
		if r.Status != types.ReceiptStatusSuccessful {
			o.Outcome = "reverted"
		}
		for _, f := range o.Frames {
			if f.Status != 1 {
				o.Outcome = "frame-failed"
			}
		}
		chain.Stop()
		l.check(&o, all[i])
		l.emit(o)
		built = blocks
	}
}

// admission offers tx to a fresh txpool (legacy pool plus frame pool) whose chain holds the blocks built so far.
func (l *lab) admission(genesis *core.Genesis, built []*types.Block, tx *types.Transaction) string {
	chain := l.importChain(genesis, built)
	defer chain.Stop()
	legacy := legacypool.New(legacypool.DefaultConfig, chain)
	frames := framepool.New(framepool.DefaultConfig, chain, legacy.HasPendingAuth)
	pool, err := txpool.New(1, chain, []txpool.SubPool{legacy, frames})
	must(err, "txpool")
	defer pool.Close()
	if err := pool.Add([]*types.Transaction{tx}, true)[0]; err != nil {
		return "refused: " + err.Error()
	}
	return "accepted"
}

func (l *lab) importChain(genesis *core.Genesis, blocks []*types.Block) *core.BlockChain {
	chain, err := core.NewBlockChain(rawdb.NewMemoryDatabase(), genesis, beacon.New(ethash.NewFaker()), &core.BlockChainConfig{ArchiveMode: true})
	must(err, "blockchain")
	if len(blocks) > 0 {
		_, err = chain.InsertChain(blocks)
		must(err, "import")
	}
	return chain
}

func (l *lab) spent(st *state.StateDB, pool common.Address) bool {
	// spent is the first declared mapping: slot 0. Key = keccak256(nullifier || slot).
	slot := crypto.Keccak256Hash(l.fx.piList[8][:], common.Hash{}.Bytes())
	return st.GetState(pool, slot) != (common.Hash{})
}

func (l *lab) emit(o outcome) { must(l.out.Encode(o), "emit") }

// decodeRevert names a revert by the pool's custom errors: "Name(arg, ...)", "empty" for no data (an exceptional
// halt), or the raw hex for anything else.
func (l *lab) decodeRevert(data []byte) string {
	if len(data) < 4 {
		return "empty"
	}
	for name, e := range l.poolABI.Errors {
		if !bytes.Equal(e.ID[:4], data[:4]) {
			continue
		}
		vals, err := e.Inputs.Unpack(data[4:])
		if err != nil {
			return name + "(undecodable)"
		}
		args := make([]string, len(vals))
		for i, v := range vals {
			switch x := v.(type) {
			case [32]byte:
				args[i] = "0x" + hex.EncodeToString(x[:])
			default:
				args[i] = fmt.Sprint(x)
			}
		}
		return name + "(" + strings.Join(args, ",") + ")"
	}
	for _, sig := range verifierErrors {
		if bytes.Equal(crypto.Keccak256([]byte(sig))[:4], data[:4]) {
			return sig
		}
	}
	return "0x" + hex.EncodeToString(data)
}

// verifierErrors are custom errors of the bb-generated UltraHonk verifier, named here by selector, since the
// verifier reverts on a bad proof instead of returning false and the pool passes that revert through.
var verifierErrors = []string{"SumcheckFailed()", "ShpleminiFailed()", "ProofLengthWrong()", "PublicInputsLengthWrong()",
	"ConsistencyCheckFailed()", "GeminiChallengeInSubgroup()", "PointAtInfinity()"}

func revertName(r string) string {
	name, _, _ := strings.Cut(r, "(")
	return name
}

// probe calls the pool from LabProbe, an outside contract, with the given method and arguments.
func (l *lab) probe(method string, args func() []any) func(b *core.BlockGen, pool common.Address) *types.Transaction {
	return func(b *core.BlockGen, pool common.Address) *types.Transaction {
		data, err := l.probeABI.Pack("probe", pool, l.pack(method, args()...))
		must(err, "pack probe")
		return l.legacyTx(b, &probeAddr, nil, data, 3_000_000)
	}
}

// check compares the outcome with the step's expectations and records PASS or FAIL with the reasons.
func (l *lab) check(o *outcome, s step) {
	var bad []string
	if s.admit {
		if s.wantAdmit == "accepted" && o.Admission != "accepted" || s.wantAdmit != "accepted" && !strings.Contains(o.Admission, s.wantAdmit) {
			bad = append(bad, fmt.Sprintf("admission %q, want %q", o.Admission, s.wantAdmit))
		}
	}
	want, sub, _ := strings.Cut(s.want, ":")
	if o.Outcome != want || want == "invalid" && !strings.Contains(o.Refusal, sub) {
		bad = append(bad, fmt.Sprintf("outcome %q (%s), want %q", o.Outcome, o.Refusal, s.want))
	}
	if s.wantSpent != "" && (o.Spent == nil || *o.Spent != (s.wantSpent == "yes")) {
		got := "unknown"
		if o.Spent != nil {
			got = fmt.Sprint(*o.Spent)
		}
		bad = append(bad, fmt.Sprintf("spent %s, want %s", got, s.wantSpent))
	}
	if s.wantRevert != "" && o.Revert != s.wantRevert && (strings.Contains(s.wantRevert, "(") || revertName(o.Revert) != s.wantRevert) {
		bad = append(bad, fmt.Sprintf("revert %q, want %q", o.Revert, s.wantRevert))
	}
	if s.wantRevert == "" && o.Revert != "" && o.Revert != "ok" {
		bad = append(bad, fmt.Sprintf("revert %q not pinned by the step", o.Revert))
	}
	if s.wantPaid != "" && o.RecipientGain != s.wantPaid {
		bad = append(bad, fmt.Sprintf("recipient gain %q, want %q", o.RecipientGain, s.wantPaid))
	}
	if s.wantOwed != "" && o.Owed != s.wantOwed {
		bad = append(bad, fmt.Sprintf("owed %q, want %q", o.Owed, s.wantOwed))
	}
	// Money: an included step that the pool pays for costs it its gas, at most the fee, on top of what the recipient
	// gains (or, if a frame failed, costs it gas with nothing paid); any other included step moves from the pool
	// exactly what the recipient gains.
	if o.Included && o.loss != nil {
		spentOnGas := new(big.Int).Sub(o.loss, o.gain)
		switch {
		case o.payerIsPool && o.Outcome == "ok":
			if spentOnGas.Sign() <= 0 || spentOnGas.Cmp(big.NewInt(fee)) > 0 {
				bad = append(bad, fmt.Sprintf("pool gas cost %s outside (0, fee %d]", spentOnGas, int64(fee)))
			}
		case o.payerIsPool:
			if spentOnGas.Sign() <= 0 || o.gain.Sign() != 0 {
				bad = append(bad, fmt.Sprintf("failed self-paid step: pool loss %s, recipient gain %s", o.loss, o.gain))
			}
		default:
			if spentOnGas.Sign() != 0 {
				bad = append(bad, fmt.Sprintf("pool loss %s differs from recipient gain %s", o.loss, o.gain))
			}
		}
	}
	l.checks++
	if len(bad) == 0 {
		o.Check = "PASS"
		return
	}
	l.failed++
	o.Check = "FAIL: " + strings.Join(bad, "; ")
}

func (l *lab) legacyTx(b *core.BlockGen, to *common.Address, value *big.Int, data []byte, gas uint64) *types.Transaction {
	fee := new(big.Int).Add(b.BaseFee(), gwei)
	tx, err := types.SignNewTx(l.funder, b.Signer(), &types.DynamicFeeTx{
		ChainID: l.config.ChainID, Nonce: b.TxNonce(l.funderA), GasTipCap: gwei, GasFeeCap: fee, Gas: gas, To: to, Value: value, Data: data,
	})
	must(err, "sign")
	return tx
}

func zero() *uint256.Int { return uint256.NewInt(0) }

// nullifierKey is the pool's nonce key for the fixture's nullifier, computed off chain the way the pool does.
func (l *lab) nullifierKey(_ *state.StateDB, _ common.Address) *uint256.Int {
	domain := crypto.Keccak256([]byte("hegota-shielded-pool-lab.nullifier-nonce-key.v1"))
	return new(uint256.Int).SetBytes(crypto.Keccak256(domain, l.fx.piList[8][:]))
}

// frameTx builds a keyed frame transaction: keys at the single-use sequence MAX_NONCE_SEQ, or the legacy account
// nonce when keys is empty.
func (l *lab) frameTx(b *core.BlockGen, pool common.Address, maxFee *big.Int, frames []types.Frame) *types.Transaction {
	return l.keyedTx(b, pool, maxFee, frames, []uint256.Int{*l.nullifierKey(nil, pool)})
}

func (l *lab) keyedTx(b *core.BlockGen, pool common.Address, maxFee *big.Int, frames []types.Frame, keys []uint256.Int) *types.Transaction {
	seq := uint64(math.MaxUint64)
	if len(keys) == 0 {
		seq = b.TxNonce(pool)
	}
	return l.keyedTxSeq(pool, maxFee, frames, keys, seq)
}

func (l *lab) keyedTxSeq(pool common.Address, maxFee *big.Int, frames []types.Frame, keys []uint256.Int, seq uint64) *types.Transaction {
	return types.NewTx(&types.FrameTx{
		ChainID: uint256.MustFromBig(l.config.ChainID), NonceKeys: keys, NonceSeq: seq, Sender: pool, Frames: frames,
		Fees: types.Fees{MaxFee: uint256.MustFromBig(maxFee), MaxPriorityFeePerGas: uint256.NewInt(1_000_000_000)},
	})
}

const (
	fee          = 10_000_000_000_000_000 // 0.01 ETH: the pool's reimbursement, and the cap on MAX_FEE
	verifyExec   = 1_000_000
	settleExec   = 100_000
	settleState  = 200_000
	recordedExec = 90_000
	// keyStateGas covers the payment approval's write of one fresh nonce-manager slot (64 bytes at 1,530 per byte).
	keyStateGas = 100_000
	scaleWei    = 10_000_000_000
)

func (l *lab) selfPay(proof []byte, safe bool) func(b *core.BlockGen, pool common.Address) *types.Transaction {
	return l.selfPayState(proof, safe, settleState)
}

func (l *lab) selfPayState(proof []byte, safe bool, settleStateGas uint64) func(b *core.BlockGen, pool common.Address) *types.Transaction {
	return func(b *core.BlockGen, pool common.Address) *types.Transaction {
		pis := l.pis()
		amount := new(big.Int).Mul(new(big.Int).SetBytes(pis[7][:]), big.NewInt(scaleWei))
		payout := new(big.Int).Sub(amount, big.NewInt(fee))
		method := "settleNaive"
		if safe {
			method = "settleSafe"
		}
		settle := l.pack(method, pis[8], l.recipient(), payout, big.NewInt(fee))
		frames := []types.Frame{
			{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: verifyExec, State: keyStateGas}, Value: zero(),
				Data: l.pack("validateKeyed", proof, pis, big.NewInt(fee), safe)},
			{Mode: types.ModeSender, GasLimits: types.Limits{Execution: settleExec, State: settleStateGas}, Value: zero(), Data: settle},
		}
		return l.frameTx(b, pool, big.NewInt(fee), frames)
	}
}

// recordedKeyed is the keyed withdraw whose VERIFY frame only checks a statement recorded earlier.
func (l *lab) recordedKeyed(b *core.BlockGen, pool common.Address) *types.Transaction {
	pis := l.pis()
	amount := new(big.Int).Mul(new(big.Int).SetBytes(pis[7][:]), big.NewInt(scaleWei))
	payout := new(big.Int).Sub(amount, big.NewInt(fee))
	frames := []types.Frame{
		{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: recordedExec, State: keyStateGas}, Value: zero(),
			Data: l.pack("validateRecordedKeyed", pis, big.NewInt(fee))},
		{Mode: types.ModeSender, GasLimits: types.Limits{Execution: settleExec, State: settleState}, Value: zero(),
			Data: l.pack("settleSafe", pis[8], l.recipient(), payout, big.NewInt(fee))},
	}
	return l.frameTx(b, pool, big.NewInt(fee), frames)
}

func (l *lab) record(b *core.BlockGen, pool common.Address) *types.Transaction {
	return l.legacyTx(b, &pool, nil, l.pack("record", l.fx.proof, l.pis()), 2_000_000)
}

// selfPayKeys is the keyed self-paid withdraw with its nonce key set replaced.
func (l *lab) selfPayKeys(keys func(*uint256.Int) []uint256.Int) func(b *core.BlockGen, pool common.Address) *types.Transaction {
	return func(b *core.BlockGen, pool common.Address) *types.Transaction {
		tx := l.selfPay(l.fx.proof, true)(b, pool)
		return l.keyedTx(b, pool, big.NewInt(fee), tx.Frames(), keys(l.nullifierKey(nil, pool)))
	}
}

// rekeyed rebuilds a keyed withdraw with another nonce key set and sequence. verifyState is the VERIFY frame's
// state gas: two fresh keys need two nonce-manager slots (2 x 97,920), so a refusal cannot come from that budget.
func (l *lab) rekeyed(base func(b *core.BlockGen, pool common.Address) *types.Transaction, keys func(*uint256.Int) []uint256.Int, seq uint64, verifyState uint64) func(b *core.BlockGen, pool common.Address) *types.Transaction {
	return func(b *core.BlockGen, pool common.Address) *types.Transaction {
		frames := base(b, pool).Frames()
		frames[0].GasLimits.State = verifyState
		return l.keyedTxSeq(pool, big.NewInt(fee), frames, keys(l.nullifierKey(nil, pool)), seq)
	}
}

// unkeyedNaive is the unkeyed self-paid withdraw (validateSelfPay, inherited from LabPool) with the account nonce:
// the path a keyed pool still exposes unless it closes it.
func (l *lab) unkeyedNaive(b *core.BlockGen, pool common.Address) *types.Transaction {
	frames := l.selfPay(l.fx.proof, false)(b, pool).Frames()
	pis := l.pis()
	frames[0].Data = l.pack("validateSelfPay", l.fx.proof, pis, big.NewInt(fee), false)
	frames[0].GasLimits.State = 0
	return l.keyedTx(b, pool, big.NewInt(fee), frames, nil)
}

func tampered(p []byte) []byte {
	q := append([]byte{}, p...)
	q[len(q)-1] ^= 1
	return q
}

func main() {
	repo := flag.String("repo", "..", "repository root")
	only := flag.String("only", "", "run only the named scenario")
	flag.Parse()
	l := &lab{repo: *repo, out: json.NewEncoder(os.Stdout)}
	l.fx = loadFixture(filepath.Join(*repo, "fixtures", "howl-ultrahonk-withdraw"))
	art, err := os.ReadFile(filepath.Join(*repo, "contracts", "out", "LabPoolKeyed.sol", "LabPoolKeyed.json"))
	must(err, "LabPool artifact (run forge build in contracts/)")
	var a struct {
		ABI      json.RawMessage         `json:"abi"`
		Bytecode struct{ Object string } `json:"bytecode"`
	}
	must(json.Unmarshal(art, &a), "artifact json")
	l.poolABI, err = abi.JSON(strings.NewReader(string(a.ABI)))
	must(err, "abi")
	l.poolCode = common.FromHex(a.Bytecode.Object)
	part, err := os.ReadFile(filepath.Join(*repo, "contracts", "out", "LabProbe.sol", "LabProbe.json"))
	must(err, "LabProbe artifact (run forge build in contracts/)")
	var pa struct {
		ABI              json.RawMessage         `json:"abi"`
		DeployedBytecode struct{ Object string } `json:"deployedBytecode"`
	}
	must(json.Unmarshal(part, &pa), "probe artifact json")
	l.probeABI, err = abi.JSON(strings.NewReader(string(pa.ABI)))
	must(err, "probe abi")
	l.probeRun = common.FromHex(pa.DeployedBytecode.Object)
	cfg := *params.AllDevChainProtocolChanges
	l.config = &cfg
	l.funder, err = crypto.GenerateKey()
	must(err, "key")
	l.funderA = crypto.PubkeyToAddress(l.funder.PublicKey)
	fmt.Fprintf(os.Stderr, "fixture: runtime %d B, proof %d B, recipient %s, root %s, nullifier %s; LAB_MAX_VERIFY_GAS=%q LAB_KEYED_ADMIT=%q MaxVerifyGas=%d\n",
		len(l.fx.runtime), len(l.fx.proof), l.recipient().Hex(), hex.EncodeToString(l.fx.piList[9][:]), hex.EncodeToString(l.fx.piList[8][:]),
		os.Getenv("LAB_MAX_VERIFY_GAS"), os.Getenv("LAB_KEYED_ADMIT"), framepool.MaxVerifyGas)

	capRefusal := "frame validation prefix exceeds gas limit"
	if framepool.MaxVerifyGas >= verifyExec {
		capRefusal = "accepted"
	}
	type sc struct {
		name          string
		recipientMode int64
		steps         []step
	}
	verifyFailed := "invalid:VERIFY frame failed"
	keyUsed := "invalid:single-use key"
	// Without the lab switch, the shared txpool check (EIP-2681) refuses NonceSeq = 2^64-1 before any frame rule.
	keyedAdmit, recordedAdmit := "nonce has max value", "nonce has max value"
	if os.Getenv("LAB_KEYED_ADMIT") == "1" {
		keyedAdmit, recordedAdmit = capRefusal, "accepted"
	}
	payout, none := "990000000000000000", "0"
	maxSeq := uint64(math.MaxUint64)
	otherKey := func(k *uint256.Int) []uint256.Int { return []uint256.Int{*new(uint256.Int).AddUint64(k, 1)} }
	// keys must be strictly increasing (consensus format rule), so the extra key follows the right one
	extraKey := func(k *uint256.Int) []uint256.Int { return []uint256.Int{*k, *new(uint256.Int).AddUint64(k, 1)} }
	sameKey := func(k *uint256.Int) []uint256.Int { return []uint256.Int{*k} }
	noKeys := func(*uint256.Int) []uint256.Int { return nil }
	keyed := l.selfPay(l.fx.proof, true)
	record := step{name: "record", build: l.record, want: "ok", wantSpent: "no", wantPaid: none}
	scenarios := []sc{
		{"K-keyed-selfpay", 0, []step{
			{name: "keyed-safe", build: keyed, admit: true, wantAdmit: keyedAdmit, want: "ok", wantSpent: "yes", wantPaid: payout, wantOwed: none},
			{name: "keyed-safe-replay", build: keyed, want: keyUsed}}},
		{"K-record-then-keyed", 0, []step{
			record,
			{name: "keyed-recorded", build: l.recordedKeyed, admit: true, wantAdmit: recordedAdmit, want: "ok", wantSpent: "yes", wantPaid: payout, wantOwed: none},
			{name: "keyed-recorded-replay", build: l.recordedKeyed, want: keyUsed}}},
		{"K-keyed-tampered", 0, []step{
			{name: "keyed-tampered", build: l.selfPay(tampered(l.fx.proof), true), want: verifyFailed, wantRevert: "ShpleminiFailed()"}}},
		{"K-keyed-naive-refusing-recipient", 1, []step{
			{name: "keyed-naive", build: l.selfPay(l.fx.proof, false), want: "frame-failed", wantSpent: "no", wantPaid: none, wantOwed: none},
			{name: "keyed-naive-replay", build: l.selfPay(l.fx.proof, false), want: keyUsed}}},
		// The keyed refusal covers keyed transactions only: the same pool's unkeyed entry still lets a failed settle
		// be replayed at the pool's cost.
		{"K-keyed-naive-then-unkeyed-replay", 1, []step{
			{name: "keyed-naive", build: l.selfPay(l.fx.proof, false), want: "frame-failed", wantSpent: "no", wantPaid: none, wantOwed: none},
			{name: "unkeyed-naive-replay-1", build: l.unkeyedNaive, want: "frame-failed", wantSpent: "no", wantPaid: none, wantOwed: none},
			{name: "unkeyed-naive-replay-2", build: l.unkeyedNaive, want: "frame-failed", wantSpent: "no", wantPaid: none, wantOwed: none}}},
		{"K-keyed-wrong-key", 0, []step{
			{name: "keyed-other-key", build: l.selfPayKeys(otherKey), want: verifyFailed, wantRevert: "BadNonceKey"}}},
		{"K-keyed-two-keys", 0, []step{
			{name: "keyed-extra-key", build: l.rekeyed(keyed, extraKey, maxSeq, 2*keyStateGas), want: verifyFailed, wantRevert: "BadNonceKey"}}},
		{"K-keyed-sequence-0", 0, []step{
			{name: "keyed-seq-0", build: l.rekeyed(keyed, sameKey, 0, keyStateGas), want: verifyFailed, wantRevert: "BadNonceKey"}}},
		{"K-legacy-nonce", 0, []step{
			{name: "legacy-nonce", build: l.selfPayKeys(noKeys), want: verifyFailed, wantRevert: "BadNonceKey"}}},
		{"K-recorded-wrong-key", 0, []step{record,
			{name: "recorded-other-key", build: l.rekeyed(l.recordedKeyed, otherKey, maxSeq, keyStateGas), want: verifyFailed, wantRevert: "BadNonceKey"}}},
		{"K-recorded-two-keys", 0, []step{record,
			{name: "recorded-extra-key", build: l.rekeyed(l.recordedKeyed, extraKey, maxSeq, 2*keyStateGas), want: verifyFailed, wantRevert: "BadNonceKey"}}},
		{"K-recorded-sequence-0", 0, []step{record,
			{name: "recorded-seq-0", build: l.rekeyed(l.recordedKeyed, sameKey, 0, keyStateGas), want: verifyFailed, wantRevert: "BadNonceKey"}}},
		{"K-outside-callers", 0, []step{
			{name: "probe-validateKeyed", build: l.probe("validateKeyed", func() []any { return []any{l.fx.proof, l.pis(), big.NewInt(fee), true} }), want: "ok", wantRevert: "NotEntryPoint()", wantSpent: "no", wantPaid: none},
			{name: "probe-validateRecordedKeyed", build: l.probe("validateRecordedKeyed", func() []any { return []any{l.pis(), big.NewInt(fee)} }), want: "ok", wantRevert: "NotEntryPoint()", wantSpent: "no", wantPaid: none}}},
	}
	ran := 0
	for _, s := range scenarios {
		if *only != "" && *only != s.name {
			continue
		}
		l.run(s.name, s.recipientMode, s.steps)
		ran++
	}
	if ran == 0 {
		must(errors.New("no scenario matched"), *only)
	}
	fmt.Fprintf(os.Stderr, "CHECKS %d of %d passed\n", l.checks-l.failed, l.checks)
	if l.failed > 0 {
		os.Exit(1)
	}
}
