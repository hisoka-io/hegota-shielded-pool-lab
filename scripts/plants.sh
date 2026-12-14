#!/usr/bin/env bash
# Show that the driver's checks can fail: plant one bug at a time, run, expect FAIL, restore byte-identical
# (sha256), run again, expect PASS. Contract plants run under the stock or keyed-stock policy; the geth plant under
# eip12907. PLANTS="name ..." runs only the named plants (the full list took 2 to 7 minutes on a 16-thread
# machine, depending on load).
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
pool=$here/contracts/src/LabPool.sol
gethf=$here/third/geth-hegota/core/types/tx_frame.go
export SKIP_DOTENV=1
plant() { # name file python-replacement-old python-replacement-new policy
  local name=$1 file=$2 old=$3 new=$4 policy=$5 before after
  if [ -n "${PLANTS:-}" ] && [[ " $PLANTS " != *" $name "* ]]; then return 0; fi
  before=$(sha256sum "$file" | cut -d' ' -f1)
  python3 - "$file" "$old" "$new" <<'PY'
import sys
p, old, new = sys.argv[1:]
s = open(p).read()
assert s.count(old) == 1, f"plant anchor not unique in {p}: {old!r}"
open(p, "w").write(s.replace(old, new))
PY
  if POLICIES=$policy bash "$here/scripts/run.sh" > "$here/runs/plant-$name.out" 2>&1; then red=no; else red=yes; fi
  grep -h '"check":"FAIL' "$here/runs/$policy.jsonl" | python3 -c 'import sys,json; [print("  red:", o["scenario"], o["step"], o["check"][:160]) for o in map(json.loads, sys.stdin)]' || true
  cp "$here/runs/$policy.jsonl" "$here/runs/plant-$name.jsonl"
  git -C "$(dirname "$file")" checkout -q -- "$(basename "$file")" 2>/dev/null || true
  [ "$file" = "$gethf" ] && git -C "$here/third/geth-hegota" checkout -q -- core/types/tx_frame.go && git -C "$here/third/geth-hegota" apply --include=core/types/tx_frame.go "$here/patches/geth/lab-verify-cap-and-12907.patch"
  after=$(sha256sum "$file" | cut -d' ' -f1)
  [ "$before" = "$after" ] || { echo "plant $name: restore mismatch $before != $after" >&2; exit 1; }
  if POLICIES=$policy bash "$here/scripts/run.sh" > "$here/runs/plant-$name-restored.out" 2>&1; then green=yes; else green=no; fi
  echo "plant $name: red=$red restored-sha256=$after green=$green"
  [ "$red" = yes ] && [ "$green" = yes ]
}
keyed=$here/contracts/src/LabPoolKeyed.sol
# The four settle guards of the self-paid withdraw.
plant state-gas-floor "$pool" \
  'if (_frameParam(FP_STATE_GAS, 1) < MIN_SETTLE_STATE_GAS) revert BadFrameShape(7);' '' stock
plant exec-gas-floor "$pool" \
  'if (_frameParam(FP_GAS, 1) < MIN_SETTLE_GAS) revert BadFrameShape(6);' '' stock
plant payout-gas-cap "$pool" \
  'recipient.call{value: payout, gas: PAYOUT_GAS}("")' 'recipient.call{value: payout}("")' stock
plant settle-reverts-on-failed-payment "$pool" \
  '        if (!ok) {
            owed[recipient] += payout;' '        if (!ok) {
            revert PaymentFailed();
            owed[recipient] += payout;' stock
# The frame list the VERIFY frame binds.
plant frame-count "$pool" \
  'if (_txParam(TX_CURRENT_FRAME) != 0 || _txParam(TX_FRAME_COUNT) != 2) revert BadFrameShape(2);' '' stock
plant settle-mode "$pool" \
  'if (_frameParam(FP_MODE, 1) != MODE_SENDER) revert BadFrameShape(3);' '' stock
plant settle-target "$pool" \
  'if (_frameParam(FP_TARGET, 1) != uint256(uint160(address(this)))) revert BadFrameShape(4);' '' stock
plant settle-flags-value "$pool" \
  'if (_frameParam(FP_FLAGS, 1) != 0 || _frameParam(FP_VALUE, 1) != 0) revert BadFrameShape(5);' '' stock
plant settle-data "$pool" \
  'if (keccak256(_frameData(1)) != keccak256(settle)) revert SettleMismatch();' '' stock
plant fee-budget-two-frames "$pool" \
  'revert BadFrameShape(2);
        uint256 maxFee = _txParam(TX_MAX_FEE);
        if (maxFee > fee) revert MaxFeeAboveFee(maxFee, fee);' 'revert BadFrameShape(2);' stock
# The statement and the proof.
plant verify-in-validate "$pool" \
  '        _requireTwoFrames(fee, settle);
        _verify(proof, pis);' '        _requireTwoFrames(fee, settle);' stock
plant recorded-check "$pool" \
  'if (!recorded[statement]) revert NotRecorded(statement);' '' stock
plant root-check "$pool" \
  'if (pis[9] != root) revert UnknownRoot(pis[9]);' '' stock
plant statement-spent-check "$pool" \
  '        nullifier = pis[8];
        if (spent[nullifier]) revert AlreadySpent(nullifier);' '        nullifier = pis[8];' stock
# Who may call.
plant entry-point-selfpay "$pool" \
  'bool safe) external {
        if (msg.sender != ENTRY_POINT) revert NotEntryPoint();' 'bool safe) external {' stock
plant entry-point-recorded "$pool" \
  'function validateRecorded(bytes32[] calldata pis, uint256 fee) external {
        if (msg.sender != ENTRY_POINT) revert NotEntryPoint();' 'function validateRecorded(bytes32[] calldata pis, uint256 fee) external {' stock
plant entry-point-atomic "$pool" \
  'function withdrawAtomic(bytes calldata proof, bytes32[] calldata pis, uint256 fee) external {
        if (msg.sender != ENTRY_POINT) revert NotEntryPoint();' 'function withdrawAtomic(bytes calldata proof, bytes32[] calldata pis, uint256 fee) external {' stock
plant self-settle-safe "$pool" \
  'function settleSafe(bytes32 nullifier, address recipient, uint256 payout, uint256 fee) external {
        if (msg.sender != address(this)) revert NotSelf();' 'function settleSafe(bytes32 nullifier, address recipient, uint256 payout, uint256 fee) external {' stock
plant self-settle-naive "$pool" \
  'function settleNaive(bytes32 nullifier, address recipient, uint256 payout, uint256 fee) external {
        if (msg.sender != address(this)) revert NotSelf();' 'function settleNaive(bytes32 nullifier, address recipient, uint256 payout, uint256 fee) external {' stock
# The DEFAULT-frame atomic withdraw.
plant atomic-frame-shape "$pool" \
  'if (_txParam(TX_CURRENT_FRAME) != 0 || _txParam(TX_FRAME_COUNT) != 1) revert BadFrameShape(1);' '' stock
plant fee-budget-atomic "$pool" \
  'revert BadFrameShape(1);
        uint256 maxFee = _txParam(TX_MAX_FEE);
        if (maxFee > fee) revert MaxFeeAboveFee(maxFee, fee);' 'revert BadFrameShape(1);' stock
plant eip12907-rule "$gethf" \
  'if labEIP12907 && frame.Flags&ApproveScopeMask != 0 && frame.Mode != ModeVerify {' 'if false && labEIP12907 && frame.Flags&ApproveScopeMask != 0 && frame.Mode != ModeVerify {' eip12907
# The EIP-8250 keyed withdraw.
plant keyed-nonce-key "$keyed" \
  '        _requireKey(nullifier);
        bytes memory settle = safe' '        bytes memory settle = safe' keyed-stock
plant keyed-recorded-key "$keyed" \
  '        if (!recorded[statement]) revert NotRecorded(statement);
        _requireKey(nullifier);' '        if (!recorded[statement]) revert NotRecorded(statement);' keyed-stock
plant keyed-count "$keyed" 'count != 1 || ' '' keyed-stock
plant keyed-key "$keyed" 'key != nonceKey(nullifier) || ' '' keyed-stock
plant keyed-seq "$keyed" ' || seq != MAX_NONCE_SEQ' '' keyed-stock
plant keyed-entry-point "$keyed" \
  'uint256 fee, bool safe) external {
        if (msg.sender != ENTRY_POINT) revert NotEntryPoint();' 'uint256 fee, bool safe) external {' keyed-stock
plant keyed-recorded-entry-point "$keyed" \
  'function validateRecordedKeyed(bytes32[] calldata pis, uint256 fee) external {
        if (msg.sender != ENTRY_POINT) revert NotEntryPoint();' 'function validateRecordedKeyed(bytes32[] calldata pis, uint256 fee) external {' keyed-stock
echo "plants: all red when planted, green when restored"
