// Copyright 2026 The hegota-shielded-pool-lab authors.
// SPDX-License-Identifier: LGPL-3.0-or-later
//
// Command driver measures shielded-pool withdrawal flows under EIP-8141 frame transactions, with a real UltraHonk
// withdraw verifier, inside go-ethereum's own consensus and transaction-pool code (hegota-devnet-0, imported as a
// library). Each scenario builds a fresh in-memory chain:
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
	// delegateRuntime runs as the 0xef0101 recipient's delegate and reads the recipient's own slot 0, set in genesis:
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

// genesis holds the funder, the verifier runtime, the recipient's delegate and the recipient as an EIP-7851
// 0xef0101 account (ECDSA disabled, delegated). recipientMode sets the recipient's slot 0.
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
	g.Alloc[l.recipient()] = types.Account{Code: append(common.FromHex("ef0101"), delegateAddr.Bytes()...), Storage: storage}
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
		return l.legacyTx(b, nil, eth(20), append(append([]byte{}, l.poolCode...), args...), 30_000_000)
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
			o.Intrinsic, _ = types.FrameTxIntrinsicGas(tx.Frames(), *tx.FrameSender())
			o.Floor, _ = types.FrameTxFloorGas(tx.Frames())
			if p, err := framepool.ClassifyPrefix(tx.Frames(), *tx.FrameSender()); err == nil {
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

func (l *lab) frameTx(b *core.BlockGen, pool common.Address, maxFee *big.Int, frames []types.Frame) *types.Transaction {
	return types.NewTx(&types.FrameTx{
		ChainID: uint256.MustFromBig(l.config.ChainID), Nonce: b.TxNonce(pool), Sender: pool, Frames: frames,
		Fees: types.Fees{MaxFee: uint256.MustFromBig(maxFee), MaxPriorityFeePerGas: uint256.NewInt(1_000_000_000)},
	})
}

const (
	fee          = 10_000_000_000_000_000 // 0.01 ETH: the pool's reimbursement, and the cap on MAX_FEE
	verifyExec   = 1_000_000
	recordedExec = 90_000
	settleExec   = 100_000
	settleState  = 200_000
	scaleWei     = 10_000_000_000
)

func (l *lab) selfPay(proof []byte, safe bool) func(b *core.BlockGen, pool common.Address) *types.Transaction {
	return l.selfPayState(proof, safe, settleState)
}

func (l *lab) selfPayState(proof []byte, safe bool, settleStateGas uint64) func(b *core.BlockGen, pool common.Address) *types.Transaction {
	return l.selfPayWith(proof, safe, selfPayEdits{frames: func(fr []types.Frame, _ common.Address) { fr[1].GasLimits.State = settleStateGas }})
}

// selfPayEdits changes one part of a self-paid withdraw, to show that the pool refuses it.
type selfPayEdits struct {
	pis    func([][32]byte)                    // the public inputs the VERIFY frame and the settle data carry
	payout func(*big.Int)                      // the payout the settle data carries
	frames func([]types.Frame, common.Address) // the frames, after they are built (pool address given)
	maxFee *big.Int                            // the transaction's fee budget, if not the fee
}

func (l *lab) selfPayWith(proof []byte, safe bool, e selfPayEdits) func(b *core.BlockGen, pool common.Address) *types.Transaction {
	return func(b *core.BlockGen, pool common.Address) *types.Transaction {
		pis := l.pis()
		if e.pis != nil {
			e.pis(pis)
		}
		amount := new(big.Int).Mul(new(big.Int).SetBytes(pis[7][:]), big.NewInt(scaleWei))
		payout := new(big.Int).Sub(amount, big.NewInt(fee))
		if e.payout != nil {
			e.payout(payout)
		}
		method := "settleNaive"
		if safe {
			method = "settleSafe"
		}
		settle := l.pack(method, pis[8], l.recipient(), payout, big.NewInt(fee))
		frames := []types.Frame{
			{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: verifyExec}, Value: zero(),
				Data: l.pack("validateSelfPay", proof, pis, big.NewInt(fee), safe)},
			{Mode: types.ModeSender, GasLimits: types.Limits{Execution: settleExec, State: settleState}, Value: zero(), Data: settle},
		}
		if e.frames != nil {
			e.frames(frames, pool)
		}
		maxFee := big.NewInt(fee)
		if e.maxFee != nil {
			maxFee = e.maxFee
		}
		return l.frameTx(b, pool, maxFee, frames)
	}
}

// selfPayDrain is a valid self-paid withdraw with a third frame appended: a SENDER frame, so it runs as the pool,
// that sends 5 ETH of the pool's balance to an outside address.
func (l *lab) selfPayDrain(b *core.BlockGen, pool common.Address) *types.Transaction {
	tx := l.selfPay(l.fx.proof, true)(b, pool)
	thief := common.HexToAddress("0x00000000000000000000000000000000000b0300")
	frames := append(tx.Frames(), types.Frame{Mode: types.ModeSender, Target: &thief, GasLimits: types.Limits{Execution: 30_000, State: 200_000}, Value: uint256.MustFromBig(eth(5))})
	return l.frameTx(b, pool, big.NewInt(fee), frames)
}

func (l *lab) recordedPay(b *core.BlockGen, pool common.Address) *types.Transaction {
	pis := l.pis()
	amount := new(big.Int).Mul(new(big.Int).SetBytes(pis[7][:]), big.NewInt(scaleWei))
	payout := new(big.Int).Sub(amount, big.NewInt(fee))
	frames := []types.Frame{
		{Mode: types.ModeVerify, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: recordedExec}, Value: zero(),
			Data: l.pack("validateRecorded", pis, big.NewInt(fee))},
		{Mode: types.ModeSender, GasLimits: types.Limits{Execution: settleExec, State: settleState}, Value: zero(),
			Data: l.pack("settleSafe", pis[8], l.recipient(), payout, big.NewInt(fee))},
	}
	return l.frameTx(b, pool, big.NewInt(fee), frames)
}

func (l *lab) atomicDefault(b *core.BlockGen, pool common.Address) *types.Transaction {
	return l.atomicWith(big.NewInt(fee), false)(b, pool)
}

// atomicWith builds the DEFAULT-frame atomic withdraw with a fee budget, optionally followed by a SENDER frame that
// sends 5 ETH of the pool's balance to an outside address.
func (l *lab) atomicWith(maxFee *big.Int, drain bool) func(b *core.BlockGen, pool common.Address) *types.Transaction {
	return func(b *core.BlockGen, pool common.Address) *types.Transaction {
		frames := []types.Frame{
			{Mode: types.ModeDefault, Flags: types.ApproveExecutionAndPayment, GasLimits: types.Limits{Execution: verifyExec, State: settleState}, Value: zero(),
				Data: l.pack("withdrawAtomic", l.fx.proof, l.pis(), big.NewInt(fee))},
		}
		if drain {
			thief := common.HexToAddress("0x00000000000000000000000000000000000b0300")
			frames = append(frames, types.Frame{Mode: types.ModeSender, Target: &thief, GasLimits: types.Limits{Execution: 30_000, State: 200_000}, Value: uint256.MustFromBig(eth(5))})
		}
		return l.frameTx(b, pool, maxFee, frames)
	}
}

func (l *lab) plainWithdraw(proof []byte) func(b *core.BlockGen, pool common.Address) *types.Transaction {
	return func(b *core.BlockGen, pool common.Address) *types.Transaction {
		return l.legacyTx(b, &pool, nil, l.pack("withdraw", proof, l.pis()), 2_000_000)
	}
}

func (l *lab) record(b *core.BlockGen, pool common.Address) *types.Transaction {
	return l.legacyTx(b, &pool, nil, l.pack("record", l.fx.proof, l.pis()), 2_000_000)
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
	art, err := os.ReadFile(filepath.Join(*repo, "contracts", "out", "LabPool.sol", "LabPool.json"))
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
	fmt.Fprintf(os.Stderr, "fixture: runtime %d B, proof %d B, recipient %s, root %s, nullifier %s; LAB_MAX_VERIFY_GAS=%q LAB_EIP12907=%q MaxVerifyGas=%d\n",
		len(l.fx.runtime), len(l.fx.proof), l.recipient().Hex(), hex.EncodeToString(l.fx.piList[9][:]), hex.EncodeToString(l.fx.piList[8][:]),
		os.Getenv("LAB_MAX_VERIFY_GAS"), os.Getenv("LAB_EIP12907"), framepool.MaxVerifyGas)

	// Expectations that follow the lab switches: the public mempool cap and the EIPs#12907 rule.
	capRefusal := "frame validation prefix exceeds gas limit"
	if framepool.MaxVerifyGas >= verifyExec {
		capRefusal = "accepted"
	}
	defaultWant, defaultAdmit, defaultSpent := "ok", "sender verification must target sender", "yes"
	// Under the EIPs#12907 rule a DEFAULT frame carrying approval flags is malformed: refused before any frame runs,
	// so no revert data. Without it the atomic frame runs, and a refusal names the pool's check.
	// With a SENDER frame appended, the failed atomic frame leaves execution unapproved when that frame starts.
	defaultRefused, drainRefused := "invalid:no frame approved gas payment", "invalid:SENDER frame before execution approval"
	defaultRevert := func(r string) string { return r }
	if os.Getenv("LAB_EIP12907") == "1" {
		defaultWant, defaultAdmit, defaultSpent = "invalid:valid only on VERIFY frames", "valid only on VERIFY frames", ""
		defaultRefused, drainRefused = "invalid:valid only on VERIFY frames", "invalid:valid only on VERIFY frames"
		defaultRevert = func(string) string { return "" }
	}
	type sc struct {
		name          string
		recipientMode int64
		steps         []step
	}
	verifyFailed := "invalid:VERIFY frame failed"
	nullifier := "0x" + hex.EncodeToString(l.fx.piList[8][:])
	alreadySpent := "AlreadySpent(" + nullifier + ")"
	payout, none := "990000000000000000", "0"
	pisCopy := func() []any { return []any{l.pis(), big.NewInt(fee)} }
	settleArgs := func() []any {
		return []any{l.fx.piList[8], l.recipient(), new(big.Int).SetUint64(990000000000000000), big.NewInt(fee)}
	}
	scenarios := []sc{
		{"A-plain-withdraw", 0, []step{
			{name: "withdraw", build: l.plainWithdraw(l.fx.proof), admit: true, wantAdmit: "accepted", want: "ok", wantSpent: "yes", wantPaid: "1000000000000000000"}}},
		{"A-plain-withdraw-tampered", 0, []step{
			{name: "withdraw-tampered", build: l.plainWithdraw(tampered(l.fx.proof)), want: "reverted", wantSpent: "no", wantPaid: none}}},
		{"B-selfpay-verify-in-VERIFY", 0, []step{
			{name: "selfpay-safe", build: l.selfPay(l.fx.proof, true), admit: true, wantAdmit: capRefusal, want: "ok", wantSpent: "yes", wantPaid: payout, wantOwed: none},
			{name: "selfpay-safe-replay", build: l.selfPay(l.fx.proof, true), want: verifyFailed, wantRevert: alreadySpent}}},
		{"B-selfpay-tampered", 0, []step{
			{name: "selfpay-tampered", build: l.selfPay(tampered(l.fx.proof), true), want: verifyFailed, wantRevert: "ShpleminiFailed()"}}},
		{"C-record-then-selfpay", 0, []step{
			{name: "record", build: l.record, admit: true, wantAdmit: "accepted", want: "ok", wantSpent: "no", wantPaid: none},
			{name: "selfpay-recorded", build: l.recordedPay, admit: true, wantAdmit: "accepted", want: "ok", wantSpent: "yes", wantPaid: payout, wantOwed: none},
			{name: "selfpay-recorded-replay", build: l.recordedPay, admit: true, wantAdmit: "validation prefix frame failed", want: verifyFailed, wantRevert: alreadySpent}}},
		{"C-selfpay-unrecorded", 0, []step{
			{name: "selfpay-recorded-without-record", build: l.recordedPay, admit: true, wantAdmit: "validation prefix frame failed", want: verifyFailed, wantRevert: "NotRecorded"}}},
		{"D-default-frame-atomic", 0, []step{
			{name: "atomic-default", build: l.atomicDefault, admit: true, wantAdmit: defaultAdmit, want: defaultWant, wantSpent: defaultSpent},
			{name: "atomic-default-replay", build: l.atomicDefault, want: "invalid:no frame approved gas payment", wantRevert: alreadySpent}}},
		{"D-atomic-extra-frame", 0, []step{
			{name: "atomic-plus-drain", build: l.atomicWith(big.NewInt(fee), true), want: drainRefused, wantRevert: defaultRevert("BadFrameShape(1)")}}},
		{"D-atomic-fee-budget-above-fee", 0, []step{
			{name: "atomic-maxfee-fee-plus-1", build: l.atomicWith(big.NewInt(fee+1), false), want: defaultRefused, wantRevert: defaultRevert(fmt.Sprintf("MaxFeeAboveFee(%d,%d)", int64(fee+1), int64(fee)))}}},
		{"E-naive-settle-refusing-recipient", 1, []step{
			{name: "selfpay-naive", build: l.selfPay(l.fx.proof, false), want: "frame-failed", wantSpent: "no", wantPaid: none, wantOwed: none},
			{name: "selfpay-naive-replay-1", build: l.selfPay(l.fx.proof, false), want: "frame-failed", wantSpent: "no", wantPaid: none, wantOwed: none},
			{name: "selfpay-naive-replay-2", build: l.selfPay(l.fx.proof, false), want: "frame-failed", wantSpent: "no", wantPaid: none, wantOwed: none}}},
		{"E-safe-settle-refusing-recipient", 1, []step{
			{name: "selfpay-safe", build: l.selfPay(l.fx.proof, true), want: "ok", wantSpent: "yes", wantPaid: none, wantOwed: payout},
			{name: "selfpay-safe-replay", build: l.selfPay(l.fx.proof, true), want: verifyFailed, wantRevert: alreadySpent}}},
		{"E-safe-settle-gas-burning-recipient", 2, []step{
			{name: "selfpay-safe", build: l.selfPay(l.fx.proof, true), want: "ok", wantSpent: "yes", wantPaid: none, wantOwed: payout},
			{name: "selfpay-safe-replay", build: l.selfPay(l.fx.proof, true), want: verifyFailed, wantRevert: alreadySpent}}},
		{"E-safe-settle-state-starved", 0, []step{
			{name: "selfpay-safe-state-0", build: l.selfPayState(l.fx.proof, true, 0), want: verifyFailed, wantRevert: "BadFrameShape(7)"}}},
		{"E-safe-settle-execution-starved", 0, []step{
			{name: "selfpay-safe-exec-21000", build: l.selfPayWith(l.fx.proof, true, selfPayEdits{frames: func(fr []types.Frame, _ common.Address) { fr[1].GasLimits.Execution = 21_000 }}), want: verifyFailed, wantRevert: "BadFrameShape(6)"}}},
		{"F-appended-drain-frame", 0, []step{
			{name: "selfpay-plus-drain", build: l.selfPayDrain, want: verifyFailed, wantRevert: "BadFrameShape(2)"}}},
		{"F-settle-frame-default-mode", 0, []step{
			{name: "settle-as-default", build: l.selfPayWith(l.fx.proof, true, selfPayEdits{frames: func(fr []types.Frame, pool common.Address) { fr[1].Mode, fr[1].Target = types.ModeDefault, &pool }}), want: verifyFailed, wantRevert: "BadFrameShape(3)"}}},
		{"F-settle-frame-other-target", 0, []step{
			{name: "settle-at-other-target", build: l.selfPayWith(l.fx.proof, true, selfPayEdits{frames: func(fr []types.Frame, _ common.Address) { fr[1].Target = &delegateAddr }}), want: verifyFailed, wantRevert: "BadFrameShape(4)"}}},
		{"F-settle-frame-with-value", 0, []step{
			{name: "settle-carries-1-wei", build: l.selfPayWith(l.fx.proof, true, selfPayEdits{frames: func(fr []types.Frame, _ common.Address) { fr[1].Value = uint256.NewInt(1) }}), want: verifyFailed, wantRevert: "BadFrameShape(5)"}}},
		{"F-settle-raised-payout", 0, []step{
			{name: "settle-pays-1-eth-more", build: l.selfPayWith(l.fx.proof, true, selfPayEdits{payout: func(p *big.Int) { p.Add(p, eth(1)) }}), want: verifyFailed, wantRevert: "SettleMismatch()"}}},
		{"F-fee-budget-above-fee", 0, []step{
			{name: "selfpay-maxfee-fee-plus-1", build: l.selfPayWith(l.fx.proof, true, selfPayEdits{maxFee: big.NewInt(fee + 1)}), want: verifyFailed, wantRevert: fmt.Sprintf("MaxFeeAboveFee(%d,%d)", int64(fee+1), int64(fee))}}},
		{"F-unknown-root", 0, []step{
			{name: "selfpay-other-root", build: l.selfPayWith(l.fx.proof, true, selfPayEdits{pis: func(p [][32]byte) { p[9][31] ^= 1 }}), want: verifyFailed, wantRevert: "UnknownRoot"}}},
		{"G-outside-callers", 0, []step{
			{name: "probe-validateSelfPay", build: l.probe("validateSelfPay", func() []any { return []any{l.fx.proof, l.pis(), big.NewInt(fee), true} }), want: "ok", wantRevert: "NotEntryPoint()", wantSpent: "no", wantPaid: none},
			{name: "probe-validateRecorded", build: l.probe("validateRecorded", pisCopy), want: "ok", wantRevert: "NotEntryPoint()", wantSpent: "no", wantPaid: none},
			{name: "probe-withdrawAtomic", build: l.probe("withdrawAtomic", func() []any { return []any{l.fx.proof, l.pis(), big.NewInt(fee)} }), want: "ok", wantRevert: "NotEntryPoint()", wantSpent: "no", wantPaid: none},
			{name: "probe-settleSafe", build: l.probe("settleSafe", settleArgs), want: "ok", wantRevert: "NotSelf()", wantSpent: "no", wantPaid: none},
			{name: "probe-settleNaive", build: l.probe("settleNaive", settleArgs), want: "ok", wantRevert: "NotSelf()", wantSpent: "no", wantPaid: none}}},
		{"E-default-atomic-refusing-recipient", 1, []step{
			{name: "atomic-default", build: l.atomicDefault, want: defaultRefused, wantRevert: defaultRevert("PaymentFailed()")}}},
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
