# hegota-shielded-pool-lab

Relayer-free withdrawals from a shielded pool under the Hegota transaction EIPs, measured with a real proof
verifier inside go-ethereum's own consensus and mempool code. The pool is its own EIP-8141 frame-transaction
sender and pays gas from the withdrawn value. The lab compares five withdrawal shapes against the public-mempool
limit `MAX_VERIFY_GAS` (100,000). It covers the EIP-8141 change proposed in ethereum/EIPs#12907 (head 81110233;
approval only in VERIFY frames) and an EIP-8250 variant whose nonce key is derived from the nullifier.

Headline: a VERIFY frame that runs the real verifier needs 702,138 execution gas, 7.0 times `MAX_VERIFY_GAS`, so
geth's public frame mempool at hegota-devnet-0 8baec94e refuses the self-paid withdrawal. Recording the proof first
in an ordinary transaction (940,082 gas, which needs a payer of its own) brings VERIFY to 25,969 gas, which the
mempool admits. Run it with the three commands under [Reproduce in three commands](#reproduce-in-three-commands).

**Status:** experimental. The drivers run go-ethereum's consensus and txpool code in process on in-memory chains, at
two devnet branches pinned by commit; 281 checks pass at this commit.

## Answer

- A real UltraHonk withdraw verifier (the Howl protocol's, 18 public inputs, 8,000-byte proof) run inside the
  VERIFY frame needs **702,138 execution gas** in the validation prefix, **7.0 times** `MAX_VERIFY_GAS`. geth's
  public frame mempool refuses the transaction. A block includes it directly, at **975,872 gas** in total, and the
  recipient (an EIP-7851 `0xef0101` account) is paid from the pool with the fee kept by the pool.
- Verifying the proof first in an ordinary transaction and recording it (940,082 gas) brings the frame
  transaction's VERIFY down to **25,969 gas**. The public mempool admits that withdrawal (177,031 gas), but the
  recording transaction needs a payer of its own.
- A single DEFAULT frame that verifies, marks the nullifier, pays and approves (961,690 gas) is valid in consensus
  at hegota-devnet-0 8baec94e. geth's public mempool refuses it (unrecognized validation prefix), and
  ethereum/EIPs#12907 makes it invalid. It is the one self-paid shape that is atomic on that branch: if the
  recipient refuses payment, the transaction is invalid and the pool pays nothing.
- The non-atomic shape verifies in VERIFY and marks the nullifier in a later SENDER frame. It needs four guards in
  the pool: the settle frame never reverts after approval; minimum execution and state gas for the settle frame; a
  gas cap on the payout call; and a check of the whole frame list (count, the settle frame's mode, target, flags and
  value, its exact data, and the fee budget). A planted removal of each guard, and of each frame-list field, turns a
  check red. Without the guards, anyone can replay a withdrawal whose settle frame fails, and each replay charges
  the pool **875,832 gas**; an added frame or altered settle data moves pool funds.
- With EIP-8250 (geth `bogota-devnet-2`), one nonce key `keccak256(domain, nullifier)` at the single-use sequence
  `MAX_NONCE_SEQ` makes the spend atomic with payment approval. A keyed replay is refused before any frame runs
  ("single-use key already used"), even after a failed settle frame. The guarantee covers keyed transactions: a pool
  that also exposes an unkeyed self-pay entry (as `LabPoolKeyed` does, by inheritance) still lets a failed settle be
  replayed through that entry, measured at 875,886 gas per replay, so every self-pay entry must be keyed. Cost: one
  fresh nonce-manager slot, **97,920 state gas** in the VERIFY frame.
- At bogota-devnet-2 f71f4be8 the shared txpool refuses every single-use keyed frame transaction (`nonce has max
  value`) while consensus accepts it. With that one check lifted, the mempool admits the recorded keyed withdrawal
  (VERIFY 28,431 gas).

## Reproduce in three commands

```bash
bash scripts/fetch-geth.sh && bash scripts/fetch-geth-bogota.sh   # go-ethereum at the pinned commits + lab patch
bash scripts/run.sh                                                # 6 policies, 281 checks; writes runs/*.jsonl
python3 scripts/table.py runs                                      # the gas table
```

Needs Go 1.25.0 or newer (the version both `go.mod` files set; `GOTOOLCHAIN=auto` fetches it), Foundry (forge, solc
0.8.28), Python 3 and git. The first run fetches go-ethereum from GitHub (223 MB in third/), Go modules from the
module proxy, and go1.25.0 when an older Go is on PATH; later runs work offline. With warm caches `scripts/run.sh`
took 58 s and about 300 MB peak memory. `bash scripts/plants.sh` shows that each guard's check can fail (29
plants). Details in [REPRODUCE.md](REPRODUCE.md).

## Headline numbers

| Shape (go-ethereum branch) | Total gas | VERIFY prefix execution | Public mempool | Tag |
|---|---:|---:|---|---|
| Ordinary withdraw, any payer, real verifier (hegota-devnet-0) | 955,368 | none | accepted | MEASURED |
| Self-pay, proof verified in VERIFY, safe settle (hegota-devnet-0) | 975,872 | 702,138 | refused: prefix exceeds gas limit | MEASURED |
| Record proof, then self-pay from the record (hegota-devnet-0) | 940,082 + 177,031 | 25,969 | accepted, accepted | MEASURED |
| One DEFAULT frame, stateful approval (hegota-devnet-0) | 961,690 | none, no VERIFY frame | refused: unrecognized prefix; invalid under #12907 | MEASURED |
| Naive settle, refusing recipient, per replay (hegota-devnet-0) | 875,832 charged to the pool | 702,148 | not offered | MEASURED |
| EIP-8250 keyed self-pay, proof in VERIFY (bogota-devnet-2) | 1,088,825 | 704,505 + 97,920 state | refused: nonce has max value | MEASURED |
| EIP-8250 record, then keyed self-pay (bogota-devnet-2) | 946,104 + 290,079 | 28,431 + 97,920 state | refused; accepted with the lab switch | MEASURED |

Gas schedules differ between the two branches (each pins its own EIP-8037 revision), so compare rows within one
branch. Every row comes from `runs/*.jsonl`; per-frame figures and all scenarios are in [RESULTS.md](RESULTS.md).

## What it builds on

- halo2-privacy-frames (MIT, ETHGlobal Mumbai 2026) by sachindkagrawal15 showed a self-paying pool withdrawal in an
  EIP-8141 frame transaction with a Halo2 verifier, and the safe settle pattern this lab's `settleSafe` follows. This
  lab adds a production-sized verifier, the hegota-devnet-0 and bogota-devnet-2 clients, the #12907 comparison and
  the EIP-8250 keyed variant.
- "Frame Transactions and the Three Gates to Privacy" (Toni Wahrstaetter, ethresear.ch) analyses the mempool limits
  these measurements exercise.
- go-ethereum (LGPL-3.0), imported as a library by the two drivers.
- The verifier and proof are a Howl withdraw (hisoka-io/darkpool at commit b17ae056, Apache-2.0).

Full list with licences: [SOURCES.md](SOURCES.md).

## Scope and limits

- `LabPool` is a measurement harness. It holds one root, takes the fee as a frame parameter rather than from the
  proven statement, reads the root, recipient, value and nullifier from the proven statement, and does not
  recompute the statement's other bound parameters for the lab chain. With one proof fixture, each chain spends
  one nullifier.
- The drivers execute go-ethereum's consensus code (`core.GenerateChain`, `core.BlockChain.InsertChain`) and its
  txpool (legacy pool plus frame pool) in process, on in-memory databases. Keys are generated per run and discarded.
- The recipient is installed in genesis with the exact delegation bytes each branch defines: EIP-7851 `0xef0101`
  on hegota-devnet-0 (`core/types/tx_setcode.go:42,73` at 8baec94e), EIP-7702 `0xef0100` on bogota-devnet-2
  (`core/types/tx_setcode.go:34` at f71f4be8), which has no EIP-7851.
- The lab patch adds four switches to go-ethereum, all off by default: the prefix gas cap, the #12907 rule, the
  keyed-admission check (bogota), and `LAB_REVERT_DATA=1`, which appends the failing frame's revert data to geth's
  refusal message so each check can name the pool error that refused a step. `scripts/run.sh` sets it.

## Licence

MIT OR Apache-2.0, except `driver/`, `driver8250/` and `patches/geth/` (LGPL-3.0-or-later, as they import or modify
go-ethereum) and the `.hex` files under `fixtures/` (Apache-2.0, from the Howl protocol). See [LICENSE](LICENSE) and
[NOTICE](NOTICE).
