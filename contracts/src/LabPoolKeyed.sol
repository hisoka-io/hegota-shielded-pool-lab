// SPDX-License-Identifier: MIT OR Apache-2.0
pragma solidity 0.8.28;

import {LabPool, IHonkVerifier} from "./LabPool.sol";

/// @title LabPoolKeyed
/// @notice LabPool with an EIP-8250 keyed-nonce withdraw: the frame transaction selects one nonce key derived from
///         the nullifier at the single-use sequence MAX_NONCE_SEQ. The protocol consumes that key when the VERIFY
///         frame approves payment, so a spent note is refused before any of its frames run, whatever happens in the
///         settle frame. The pool's own spent mark stays as a mirror for its other exit paths.
contract LabPoolKeyed is LabPool {
    uint256 public constant MAX_NONCE_SEQ = type(uint64).max;
    bytes32 public constant KEY_DOMAIN = keccak256("hegota-shielded-pool-lab.nullifier-nonce-key.v1");

    uint256 internal constant TX_NONCE_SEQ = 0x01;
    uint256 internal constant TX_NONCE_KEY_COUNT = 0x0e;
    uint256 internal constant TX_FIRST_NONCE_KEY = 0x10;

    error BadNonceKey(uint256 count, uint256 key, uint256 seq);

    constructor(IHonkVerifier verifier_, bytes32 root_) payable LabPool(verifier_, root_) {}

    function nonceKey(bytes32 nullifier) public pure returns (uint256) {
        return uint256(keccak256(abi.encode(KEY_DOMAIN, nullifier)));
    }

    /// @notice VERIFY frame of a self-paid keyed withdraw. Same checks as validateSelfPay, plus: exactly one nonce
    ///         key, equal to nonceKey(nullifier), at sequence MAX_NONCE_SEQ.
    function validateKeyed(bytes calldata proof, bytes32[] calldata pis, uint256 fee, bool safe) external {
        if (msg.sender != ENTRY_POINT) revert NotEntryPoint();
        (bytes32 nullifier, address recipient, uint256 amount) = _statement(pis, fee);
        _requireKey(nullifier);
        bytes memory settle = safe
            ? abi.encodeCall(this.settleSafe, (nullifier, recipient, amount - fee, fee))
            : abi.encodeCall(this.settleNaive, (nullifier, recipient, amount - fee, fee));
        _requireTwoFrames(fee, settle);
        _verify(proof, pis);
        _approve();
    }

    /// @notice VERIFY frame of a keyed withdraw whose proof was recorded earlier by record(): no proof work, so the
    ///         frame fits a small validation budget.
    function validateRecordedKeyed(bytes32[] calldata pis, uint256 fee) external {
        if (msg.sender != ENTRY_POINT) revert NotEntryPoint();
        (bytes32 nullifier, address recipient, uint256 amount) = _statement(pis, fee);
        bytes32 statement = keccak256(abi.encode(pis));
        if (!recorded[statement]) revert NotRecorded(statement);
        _requireKey(nullifier);
        _requireTwoFrames(fee, abi.encodeCall(this.settleSafe, (nullifier, recipient, amount - fee, fee)));
        _approve();
    }

    /// @dev Exactly one nonce key, equal to nonceKey(nullifier), at the single-use sequence MAX_NONCE_SEQ.
    function _requireKey(bytes32 nullifier) internal view {
        uint256 count = _txParam(TX_NONCE_KEY_COUNT);
        uint256 key = _txParam(TX_FIRST_NONCE_KEY);
        uint256 seq = _txParam(TX_NONCE_SEQ);
        if (count != 1 || key != nonceKey(nullifier) || seq != MAX_NONCE_SEQ) revert BadNonceKey(count, key, seq);
    }
}
