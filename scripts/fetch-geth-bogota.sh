#!/usr/bin/env bash
# Fetch go-ethereum at the pinned bogota-devnet-2 commit (EIP-8250 keyed nonces) into third/geth-bogota and apply the lab patch.
# The patch changes nothing unless LAB_MAX_VERIFY_GAS, LAB_KEYED_ADMIT or LAB_REVERT_DATA is set in geth's environment.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
pin=f71f4be8027bc0828148ae03424231092ed7ab66
dst=$here/third/geth-bogota
if [ ! -d "$dst/.git" ]; then
  mkdir -p "$here/third"
  git init -q "$dst"
  git -C "$dst" remote add origin https://github.com/ethereum/go-ethereum
fi
git -C "$dst" fetch -q --depth 1 origin "$pin"
git -C "$dst" checkout -q --force "$pin"
git -C "$dst" clean -qfd
[ "$(git -C "$dst" rev-parse HEAD)" = "$pin" ] || { echo "fetch-geth: HEAD is not $pin" >&2; exit 1; }
git -C "$dst" apply "$here/patches/geth/lab-verify-cap-bogota.patch"
echo "fetch-geth: $dst at $pin with the lab patch applied"
