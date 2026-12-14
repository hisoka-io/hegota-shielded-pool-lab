#!/usr/bin/env bash
# Fetch go-ethereum at the pinned hegota-devnet-0 commit into third/geth-hegota and apply the lab patch.
# The patch changes nothing unless LAB_MAX_VERIFY_GAS, LAB_EIP12907 or LAB_REVERT_DATA is set in geth's environment.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
pin=8baec94eeeb3e0052f663eb385aa48f63c408c01
dst=$here/third/geth-hegota
if [ ! -d "$dst/.git" ]; then
  mkdir -p "$here/third"
  git init -q "$dst"
  git -C "$dst" remote add origin https://github.com/ethereum/go-ethereum
fi
git -C "$dst" fetch -q --depth 1 origin "$pin"
git -C "$dst" checkout -q --force "$pin"
git -C "$dst" clean -qfd
[ "$(git -C "$dst" rev-parse HEAD)" = "$pin" ] || { echo "fetch-geth: HEAD is not $pin" >&2; exit 1; }
git -C "$dst" apply "$here/patches/geth/lab-verify-cap-and-12907.patch"
echo "fetch-geth: $dst at $pin with the lab patch applied"
