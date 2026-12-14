# Reproduce

## Requirements

- Go 1.25.0 or newer, the version `driver/go.mod` and `driver8250/go.mod` set (the runs here used go1.25.0). With Go's
  default `GOTOOLCHAIN=auto`, an older Go on PATH downloads go1.25.0 on the first build.
- Foundry with solc 0.8.28 available to `forge build` (the runs here used forge 1.3.2).
- Python 3, git, and disk for the two go-ethereum checkouts (third/, 223 MB measured) plus the Go module cache the
  first build fills.
- Network access on the first run: the fetch scripts download go-ethereum from GitHub, and the first build
  downloads Go modules from the module proxy, plus go1.25.0 when an older Go is on PATH. Later runs work offline.
  Both drivers run go-ethereum's consensus and txpool code in process on in-memory chains, with keys generated per
  run.

## Steps

```bash
bash scripts/fetch-geth.sh          # go-ethereum hegota-devnet-0 at 8baec94e into third/geth-hegota, plus the lab patch
bash scripts/fetch-geth-bogota.sh   # go-ethereum bogota-devnet-2 at f71f4be8 into third/geth-bogota, plus the lab patch
bash scripts/run.sh                 # builds contracts and drivers, runs 6 policies; exit 0 only if every check passes
python3 scripts/table.py runs       # gas table from runs/*.jsonl
bash scripts/plants.sh              # optional: 29 plants, each red when planted and green when restored
```

Measured on a 16-thread machine with other jobs running: the two fetch scripts took 21 s; `scripts/run.sh` took
58 s with about 300 MB peak memory, on warm Go caches; `scripts/plants.sh` took 2 to 7 minutes, depending on load.

Expected `scripts/run.sh` output:

```
stock: CHECKS 58 of 58 passed
cap1m: CHECKS 58 of 58 passed
eip12907: CHECKS 57 of 57 passed
keyed-stock: CHECKS 36 of 36 passed
keyed-admit: CHECKS 36 of 36 passed
keyed-admit-cap1m: CHECKS 36 of 36 passed
```

Gas is deterministic for these commits: `runs/stock.jsonl` must show 975,872 for B `selfpay-safe` with a VERIFY
frame of 702,138, and `runs/keyed-stock.jsonl` 1,088,825 for K `keyed-safe`. Each run draws a fresh funder key,
so addresses differ between runs. Only the outside-caller probe rows carry an address in calldata, so their gas
moves by a few tens of gas between runs; every reported figure comes from the other rows.

One scenario, after `scripts/run.sh` has built the contracts. Set `LAB_REVERT_DATA=1` as run.sh does, so the checks
can read the refusing error:

```bash
cd driver && go build -o ../bin/driver . && LAB_REVERT_DATA=1 ../bin/driver -repo .. -only B-selfpay-verify-in-VERIFY
```

## What each policy changes

| Policy | Driver | Environment | Effect |
|---|---|---|---|
| stock | driver | none | go-ethereum as published at the pin |
| cap1m | driver | `LAB_MAX_VERIFY_GAS=1000000` | the frame pool admits validation prefixes up to 1,000,000 execution gas |
| eip12907 | driver | `LAB_EIP12907=1` | static validity: approval scope flags only on VERIFY frames |
| keyed-stock | driver8250 | none | go-ethereum as published at the pin |
| keyed-admit | driver8250 | `LAB_KEYED_ADMIT=1` | the txpool's EIP-2681 nonce check skips keyed frame transactions |
| keyed-admit-cap1m | driver8250 | both | as above, plus the 1,000,000 prefix cap |

The patches are in `patches/geth/`. With no variable set they leave go-ethereum's behaviour unchanged.
`scripts/run.sh` sets `LAB_REVERT_DATA=1` for every policy: it only appends the failing frame's revert data to
geth's refusal message, so a check can name the error that refused a step.

## Inputs

- `fixtures/howl-ultrahonk-withdraw/`: the verifier runtime and the `verify(bytes,bytes32[])` calldata, checked by
  `SHA256SUMS`. They come from the Howl protocol at commit b17ae056 (Apache-2.0), as extracted by the companion
  repository eth-verifier-costs (https://github.com/hisoka-io/eth-verifier-costs at commit bbcf4ae, `fixtures/howl-ultrahonk/`, same
  sha256 values).
