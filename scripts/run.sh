#!/usr/bin/env bash
# Build the lab pools and both drivers, then run every scenario under each policy.
# driver (go-ethereum hegota-devnet-0 8baec94e):
#   stock     as published: MAX_VERIFY_GAS 100,000, approval scope allowed on DEFAULT frames
#   cap1m     LAB_MAX_VERIFY_GAS=1000000: a mempool or builder that admits a 1M-gas validation prefix
#   eip12907  LAB_EIP12907=1: approval scope flags only on VERIFY frames (ethereum/EIPs#12907)
# driver8250 (go-ethereum bogota-devnet-2 f71f4be8, EIP-8250 keyed nonces):
#   keyed-stock       as published
#   keyed-admit       LAB_KEYED_ADMIT=1: the txpool's EIP-2681 nonce check skips keyed frame transactions
#   keyed-admit-cap1m LAB_KEYED_ADMIT=1 and LAB_MAX_VERIFY_GAS=1000000
# Output: runs/<policy>.jsonl (one JSON line per step) and runs/<policy>.log. Exit status 1 if any check fails.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
# LAB_REVERT_DATA=1 makes the patched geth append the failing frame's revert data to its refusal, so each check can
# name the pool error that refused a step. It changes no validity rule.
export SKIP_DOTENV=1 GOFLAGS=${GOFLAGS:--mod=mod} LAB_REVERT_DATA=1
[ -d "$here/third/geth-hegota" ] || bash "$here/scripts/fetch-geth.sh"
[ -d "$here/third/geth-bogota" ] || bash "$here/scripts/fetch-geth-bogota.sh"
(cd "$here/contracts" && forge build --quiet)
(cd "$here/driver" && go build -o "$here/bin/driver" .)
(cd "$here/driver8250" && go build -o "$here/bin/driver8250" .)
mkdir -p "$here/runs"
rc=0
for policy in ${POLICIES:-stock cap1m eip12907 keyed-stock keyed-admit keyed-admit-cap1m}; do
  bin=driver
  case $policy in
    stock) env=() ;;
    cap1m) env=(LAB_MAX_VERIFY_GAS=1000000) ;;
    eip12907) env=(LAB_EIP12907=1) ;;
    keyed-stock) bin=driver8250; env=() ;;
    keyed-admit) bin=driver8250; env=(LAB_KEYED_ADMIT=1) ;;
    keyed-admit-cap1m) bin=driver8250; env=(LAB_KEYED_ADMIT=1 LAB_MAX_VERIFY_GAS=1000000) ;;
    *) echo "unknown policy $policy" >&2; exit 2 ;;
  esac
  if (cd "$here/$bin" && env "${env[@]}" "$here/bin/$bin" -repo "$here" > "$here/runs/$policy.jsonl" 2> "$here/runs/$policy.log"); then
    echo "$policy: $(tail -n 1 "$here/runs/$policy.log")"
  else
    echo "$policy: FAILED, $(tail -n 1 "$here/runs/$policy.log")"; rc=1
  fi
done
exit $rc
