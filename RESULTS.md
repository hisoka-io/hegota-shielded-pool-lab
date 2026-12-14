# Results

Tags: **MEASURED** (run here; command and output named), **DERIVED** (arithmetic on measured values, formula
shown), **READ** (from a cited source, with file:line or link and date), **INFERRED** (reasoning).

All MEASURED values come from one `bash scripts/run.sh`, which writes `runs/<policy>.jsonl` (one JSON object per
step: outcome, receipt gas, per-frame execution and state gas, admission result, balances, recipient gain, pool
loss, `owed[recipient]`, spent mark, the pool error that refused the step, check).
`python3 scripts/table.py runs` prints the table below. Gas is deterministic for a given commit: the same proof,
code and chain give the same numbers on every run. The one exception is the outside-caller rows (G, K-outside),
whose calldata carries the pool address, which depends on the per-run funder key, so their gas moves by a few tens
of gas between runs; every figure below comes from the other rows.

Each check asserts, besides outcome and spent mark: the exact pool error that refused a step (decoded from the
failing frame's revert data, which the lab patch appends to geth's refusal when `LAB_REVERT_DATA=1`, or from the
LabProbe log), the recipient's balance gain, `owed[recipient]`, and a money rule: a step the pool pays for costs it
more than 0 and at most the 0.01 ETH fee on top of what the recipient gains (a failed self-paid step costs it gas
and pays nothing); any other step moves from the pool exactly what the recipient gains.

## 1. Setup

| Item | Value | Tag |
|---|---|---|
| go-ethereum for EIP-8141/7851/#12907 | branch `hegota-devnet-0` at `8baec94eeeb3e0052f663eb385aa48f63c408c01` (head on 2026-12-14 04:16Z by `git ls-remote`) | READ |
| go-ethereum for EIP-8250 | branch `bogota-devnet-2` at `f71f4be8027bc0828148ae03424231092ed7ab66` | READ |
| Chain config | `params.AllDevChainProtocolChanges` and `core.DeveloperGenesisBlock`, the genesis `geth --dev` builds | READ |
| Verifier | Howl UltraHonk `WithdrawVerifier` runtime, 16,928 B, sha256 of hex file `7d722673...0971` | READ |
| Proof | 8,000 B, 18 public inputs: [6] recipient, [7] value 100,000,000, [8] nullifier, [9] root | READ |
| Verifier alone on this proof | 673,039 execution gas (eth-verifier-costs, https://github.com/hisoka-io/eth-verifier-costs at commit bbcf4ae, fixtures/howl-ultrahonk/manifest.json:23) | READ |
| Lab pool | `contracts/src/LabPool.sol`, `LabPoolKeyed.sol`, solc 0.8.28, optimizer 200 runs | MEASURED |
| Value scale | 1 proven unit pays 1e10 wei, so the fixture's value pays 1 ETH | INFERRED (lab choice) |
| Fee | 0.01 ETH: the frame transaction's `max_fee` must not exceed it; the pool keeps it | INFERRED (lab choice) |

## 2. Gas per flow (go-ethereum hegota-devnet-0, stock policy)

Frames are listed as execution gas + state gas. "Invalid" means no block can include the transaction: the
validation prefix failed, so no payer was set and nobody pays.

| Scenario | Step | Outcome | Total gas | Frames | Intrinsic | Public mempool | Tag |
|---|---|---|---:|---|---:|---|---|
| A ordinary withdraw | withdraw | ok | 955,368 | (legacy tx) | | accepted | MEASURED |
| A ordinary withdraw | tampered proof | reverted | 1,970,935 | (legacy tx) | | not offered | MEASURED |
| B self-pay, proof in VERIFY | selfpay-safe | ok | 975,872 | VERIFY 702,138+0; SENDER 30,444+97,920 | 145,370 | refused: frame validation prefix exceeds gas limit | MEASURED |
| B | replay | invalid: AlreadySpent | | | 145,370 | | MEASURED |
| B | tampered proof | invalid: ShpleminiFailed (the verifier reverts; the pool passes it through) | | | 145,370 | | MEASURED |
| C record, then self-pay | record | ok | 940,082 | (legacy tx) | | accepted | MEASURED |
| C | selfpay-recorded | ok | 177,031 | VERIFY 25,969+0; SENDER 30,444+97,920 | 22,698 | accepted | MEASURED |
| C | replay | invalid: AlreadySpent | | | 22,698 | refused: validation prefix frame failed | MEASURED |
| C without the record step | selfpay-recorded | invalid: NotRecorded | | | 22,698 | refused: validation prefix frame failed | MEASURED |
| D one DEFAULT frame, stateful approval | atomic-default | ok | 961,690 | DEFAULT 720,347+97,920 | 143,423 | refused: unrecognized frame validation prefix | MEASURED |
| D | replay | invalid: AlreadySpent, no frame approved payment | | | 143,423 | | MEASURED |
| D, recipient refuses ETH | atomic-default | invalid: PaymentFailed, no frame approved payment | | | 143,423 | | MEASURED |
| D plus a SENDER frame moving 5 ETH | atomic-plus-drain | invalid: BadFrameShape(1), SENDER frame before approval | | | 149,898 | | MEASURED |
| D with max_fee = fee + 1 wei | atomic | invalid: MaxFeeAboveFee | | | 143,423 | | MEASURED |
| E naive settle, recipient refuses ETH | first | settle frame failed | 875,832 | VERIFY 702,148+0; SENDER 28,326+0 FAILED | 145,358 | | MEASURED |
| E naive | replay 1 | settle frame failed | 875,832 | same | 145,358 | | MEASURED |
| E naive | replay 2 | settle frame failed | 875,832 | same | 145,358 | | MEASURED |
| E safe settle, recipient refuses ETH | selfpay-safe | ok (owed) | 1,085,908 | VERIFY 702,138+0; SENDER 42,560+195,840 | 145,370 | | MEASURED |
| E safe | replay | invalid: AlreadySpent | | | 145,370 | | MEASURED |
| E safe settle, recipient burns gas | selfpay-safe | ok (owed) | 1,116,063 | VERIFY 702,138+0; SENDER 72,715+195,840 | 145,370 | | MEASURED |
| E safe | replay | invalid: AlreadySpent | | | 145,370 | | MEASURED |
| E safe, settle frame state gas 0 | selfpay | invalid: BadFrameShape(7) | | | 145,370 | | MEASURED |
| E safe, settle frame execution gas 21,000 | selfpay | invalid: BadFrameShape(6) | | | 145,370 | | MEASURED |
| F extra SENDER frame moving 5 ETH | selfpay-plus-drain | invalid: BadFrameShape(2) | | | 151,845 | | MEASURED |
| F settle frame in DEFAULT mode | selfpay | invalid: BadFrameShape(3) | | | 145,370 | | MEASURED |
| F settle frame at another target | selfpay | invalid: BadFrameShape(4) | | | 145,370 | | MEASURED |
| F settle frame carrying 1 wei | selfpay | invalid: BadFrameShape(5) | | | 145,370 | | MEASURED |
| F settle data paying 1 ETH more | selfpay | invalid: SettleMismatch | | | 145,370 | | MEASURED |
| F max_fee = fee + 1 wei | selfpay | invalid: MaxFeeAboveFee | | | 145,370 | | MEASURED |
| F root changed in the public inputs | selfpay | invalid: UnknownRoot | | | 145,370 | | MEASURED |
| G outside caller (LabProbe) calls validateSelfPay, validateRecorded, withdrawAtomic | probe | call refused: NotEntryPoint; nothing paid | | | | | MEASURED |
| G outside caller calls settleSafe, settleNaive | probe | call refused: NotSelf; nothing paid | | | | | MEASURED |
| Pool deploy | deploy-pool | ok | 9,923,314 | (legacy tx) | | | MEASURED |

Coverage: 58 of 58 checks pass under the stock policy (`runs/stock.log`).

Derived figures:
- VERIFY prefix of B over `MAX_VERIFY_GAS`: 702,138 / 100,000 = 7.02. **DERIVED**
- Pool overhead inside VERIFY around the verifier call: 702,138 - 673,039 = 29,099 gas (frame and statement checks,
  helper calls, calldata copy). **DERIVED** (verifier figure READ from eth-verifier-costs at bbcf4ae, RESULTS.md:210)
- Record-then-pay, both transactions: 940,082 + 177,031 = 1,117,113 gas, 141,241 more than B's single transaction.
  **DERIVED**
- In scenario E naive, the pool's balance fell by 1,577,511,513,045,624, then 1,492,362,213,388,680, then
  1,417,545,841,286,280 wei (falling base fee on the lab chain), with the nullifier unspent after each. Nobody else
  paid anything. **MEASURED** (`balances` in `runs/stock.jsonl`)

## 3. Policies: the cap and ethereum/EIPs#12907

The lab patch (`patches/geth/lab-verify-cap-and-12907.patch`) changes nothing unless an environment variable is
set. `cap1m` sets `LAB_MAX_VERIFY_GAS=1000000`; `eip12907` sets `LAB_EIP12907=1`, which applies the static rule of
#12907 (head `81110233`, open on 2026-12-14): approval scope flags only on VERIFY frames.

| Policy | B selfpay-safe admission | D atomic-default | Checks | Tag |
|---|---|---|---|---|
| stock | refused: frame validation prefix exceeds gas limit | included, 961,690 gas | 58 of 58 | MEASURED |
| cap1m | accepted | included, 961,690 gas | 58 of 58 | MEASURED |
| eip12907 | refused: frame validation prefix exceeds gas limit | invalid: approval scope flags valid only on VERIFY frames | 57 of 57 | MEASURED |

All other rows are identical across the three policies; under eip12907 every D-shaped row (with a drain frame, a
raised fee budget, or a refusing recipient) is refused by the same static rule before any frame runs. The cap is
the only thing that keeps B out of the public mempool: with it raised, B is admitted. **MEASURED**

## 4. EIP-8250 keyed nonces (go-ethereum bogota-devnet-2)

`LabPoolKeyed.validateKeyed` requires exactly one nonce key, equal to `keccak256(abi.encode(KEY_DOMAIN,
nullifier))`, at `NonceSeq = MAX_NONCE_SEQ = 2^64-1`. Payment approval writes `MAX_NONCE_SEQ` into the nonce
manager slot for that key (`core/vm/instructions_frame.go:190-210` at f71f4be8, READ), and the pre-check refuses
any later transaction that selects it (`core/state_transition.go:644-656`, READ).

| Scenario | Step | Outcome | Total gas | Frames | Intrinsic | Public mempool (stock) | Tag |
|---|---|---|---:|---|---:|---|---|
| K keyed self-pay | keyed-safe | ok, key at 2^64-1, recipient paid 0.99 ETH | 1,088,825 | VERIFY 704,505+97,920; SENDER 30,466+97,920 | 158,014 | refused: nonce has max value | MEASURED |
| K | replay | invalid: nonce too low, single-use key already used | | | 158,014 | | MEASURED |
| K record, then keyed | record | ok | 946,104 | (legacy tx) | | | MEASURED |
| K | keyed-recorded | ok, recipient paid 0.99 ETH | 290,079 | VERIFY 28,431+97,920; SENDER 30,466+97,920 | 35,342 | refused: nonce has max value | MEASURED |
| K | replay | invalid: single-use key already used | | | 35,342 | | MEASURED |
| K naive settle, recipient refuses | keyed-naive | settle frame failed, key consumed | 988,763 | VERIFY 704,515+97,920; SENDER 28,326+0 FAILED | 158,002 | | MEASURED |
| K naive | keyed replay | invalid: single-use key already used | | | 158,002 | | MEASURED |
| K naive, then unkeyed replays (inherited `validateSelfPay`, account nonce) | replay 1 and 2 | settle frame failed, nullifier unspent, pool pays | 875,886 each | VERIFY 702,170+0; SENDER 28,326+0 FAILED | 145,390 | | MEASURED |
| K tampered proof | | invalid: ShpleminiFailed | | | 158,014 | | MEASURED |
| K key not derived from the nullifier (self-pay and recorded) | | invalid: BadNonceKey | | | 158,014 / 35,342 | | MEASURED |
| K right key plus a second key (self-pay and recorded) | | invalid: BadNonceKey(2, ...) | | | 170,658 / 47,986 | | MEASURED |
| K right key at sequence 0 (self-pay and recorded) | | invalid: BadNonceKey(1, key, 0) | | | 158,030 / 35,358 | | MEASURED |
| K legacy account nonce | | invalid: BadNonceKey(0, ...) | | | 145,402 | | MEASURED |
| K outside caller calls validateKeyed, validateRecordedKeyed | probe | call refused: NotEntryPoint | | | | | MEASURED |
| Pool deploy | | ok | 1,505,229 | (legacy tx) | | | MEASURED |

Coverage: 36 of 36 checks pass under each of `keyed-stock`, `keyed-admit` and `keyed-admit-cap1m`.

| Policy (bogota-devnet-2) | keyed-safe admission | keyed-recorded admission | Tag |
|---|---|---|---|
| keyed-stock | refused: nonce has max value | refused: nonce has max value | MEASURED |
| keyed-admit (`LAB_KEYED_ADMIT=1`) | refused: frame validation prefix exceeds gas limit | accepted | MEASURED |
| keyed-admit-cap1m | accepted | accepted | MEASURED |

Observations:
- At f71f4be8 the shared txpool validation applies the EIP-2681 nonce bound to `tx.Nonce()`, which for a frame
  transaction is `NonceSeq` (`core/txpool/validation.go:141-143`, `core/types/tx_frame.go:363`, READ). Every
  single-use keyed transaction carries `NonceSeq = 2^64-1`, so the public mempool refuses all of them, while
  consensus static validation accepts them (`core/types/tx_frame.go:229-245`, READ) and blocks include them
  (MEASURED above). `LAB_KEYED_ADMIT=1` lifts only that check for keyed frame transactions.
- Keyed intrinsic gas over a legacy-nonce frame transaction of the same shape: 158,014 - 145,402 = 12,612.
  **DERIVED** (the legacy row fails in VERIFY, but intrinsic gas is computed before execution)
- With the naive settle, the keyed pool pays once (988,763 gas) and every keyed replay is refused before
  execution. On hegota-devnet-0 without keys, the same naive pool pays 875,832 gas per replay without limit.
  **MEASURED**
- Scope: the refusal covers keyed transactions only. `LabPoolKeyed` still exposes the unkeyed `validateSelfPay` it
  inherits, and after a failed keyed settle two unkeyed naive replays were each included at 875,886 gas paid by the
  pool, with the nullifier unspent (`K-keyed-naive-then-unkeyed-replay`). The keyed guarantee holds for a pool only
  if every self-pay entry it exposes is keyed. **MEASURED**
- The recipient is an EIP-7702 `0xef0100` delegated account on bogota-devnet-2, which has no EIP-7851. With that,
  the settle frame's state gas is 97,920 (one fresh slot, `spent`) on both branches. **MEASURED**

## 5. What MAX_VERIFY_GAS (100,000) rules out

- Any proof verification inside VERIFY for the verifiers measured here or cited: UltraHonk withdraw 673,039
  (READ, eth-verifier-costs at bbcf4ae, RESULTS.md:210), Groth16 over BLS12-381 through EIP-2537 320,205 (READ, eth-verifier-costs at bbcf4ae, RESULTS.md:212),
  Halo2 KZG 292,418 on the frames devnet's ethrex and 337k in revm (READ, halo2-privacy-frames README:142,
  2026-12-14). All exceed 100,000. **INFERRED** from READ values.
- What fits: proof-free validation. The recorded-statement VERIFY used 25,969 (hegota) and 28,431 plus the keyed
  slot (bogota) execution gas. **MEASURED**
- The keyed slot write is charged as state gas to the approving frame (97,920), inside `MAX_VERIFY_STATE_GAS`
  (500,000). **MEASURED** / READ (`framepool/prefix.go:33`)
- Recording moves the proof cost to an ordinary transaction that someone must pay, which brings back the question
  of who submits it and from which account. **INFERRED**

## 6. Each guard can fail (plants)

`bash scripts/plants.sh` removes one guard at a time, runs the policy that exercises it, expects a failed check,
restores the file byte-identically (sha256), and runs again. 29 of 29 are red when planted and green when restored;
the script prints the red steps of each plant. Reproduce with the script.

| Plant (guard removed) | Red step and what it shows | Tag |
|---|---|---|
| settle never reverts (settleSafe reverts on a failed payment instead of recording `owed`) | E-safe refusing and gas-burning recipients: settle frame fails, nullifier unspent, replay accepted | MEASURED |
| minimum state gas of the settle frame | E-safe-settle-state-starved: included with a failed settle | MEASURED |
| minimum execution gas of the settle frame | E-safe-settle-execution-starved: included with a failed settle | MEASURED |
| gas cap on the payout call | E-safe-settle-gas-burning-recipient: settle frame fails, replay possible | MEASURED |
| frame count | F-appended-drain-frame: an appended SENDER frame moves 5 ETH out of the pool | MEASURED |
| settle frame mode | F-settle-frame-default-mode: settle fails after approval | MEASURED |
| settle frame target | F-settle-frame-other-target: included, nothing marked or paid, pool pays gas | MEASURED |
| settle frame flags and value | F-settle-frame-with-value: settle fails after approval | MEASURED |
| settle frame data (SettleMismatch) | F-settle-raised-payout: the recipient is paid 1 ETH more than the proof allows | MEASURED |
| fee budget, two-frame path | F-fee-budget-above-fee: included with max_fee above the fee | MEASURED |
| proof check in VERIFY | B-selfpay-tampered: a tampered proof withdraws | MEASURED |
| `recorded[statement]` | C-selfpay-unrecorded: VERIFY approves with no proof and the pool pays out | MEASURED |
| root | F-unknown-root: refused by the verifier (SumcheckFailed) instead of UnknownRoot | MEASURED |
| spent check in the statement | B, C, D, E replays: included or fail later instead of refused in VERIFY | MEASURED |
| NotEntryPoint in validateSelfPay, validateRecorded, withdrawAtomic | G probes: refused by another check (HelperFailed, NotRecorded) instead | MEASURED |
| NotSelf in settleSafe, settleNaive | G probes: an outside caller marks the nullifier and is paid 0.99 ETH | MEASURED |
| atomic frame shape | D-atomic-extra-frame: included, the appended frame moves 5 ETH out of the pool | MEASURED |
| fee budget, atomic path | D-atomic-fee-budget-above-fee: included | MEASURED |
| #12907 rule disabled in the lab patch | D under eip12907: the DEFAULT-frame approval is included | MEASURED |
| nonce-key check in validateKeyed | K wrong key, two keys, sequence 0, legacy nonce: included | MEASURED |
| nonce-key check in validateRecordedKeyed | K-recorded wrong key, two keys, sequence 0: included | MEASURED |
| key count, key value, sequence (each alone) | the matching K and K-recorded row: included | MEASURED |
| NotEntryPoint in validateKeyed, validateRecordedKeyed | K probes: refused by another check instead | MEASURED |

Three guards are defence in depth in this harness: removing the root check or a NotEntryPoint check still leaves
the step refused, by the verifier or by another pool check, and only the pinned error shows the change. One change
passes every check and is equivalent here: in `settleSafe`, marking the nullifier after the payout call instead of
before. The recipient gets 30,000 gas, every pool entry it could re-enter is closed to it (`NotSelf`,
`NotEntryPoint`), and the plain `withdraw` needs about 673,000 gas for the verifier. A run with that change passes
all 58 stock checks. **MEASURED** (one run, restored by sha256) and **INFERRED** (why)
