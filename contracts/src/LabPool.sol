// SPDX-License-Identifier: MIT OR Apache-2.0
pragma solidity 0.8.28;

interface IHonkVerifier {
    function verify(bytes calldata proof, bytes32[] calldata publicInputs) external view returns (bool);
}

/// @title LabPool
/// @notice A minimal shielded-pool exit used to measure EIP-8141 withdrawal flows with a real proof verifier.
///         It checks one real UltraHonk withdraw statement of the Howl protocol (18 public inputs: [6] recipient,
///         [7] value, [8] nullifier, [9] Merkle root) against a pinned root and a spent set, and pays the recipient.
///         It is a measurement harness: it holds one root, takes the fee as a parameter rather than from the proven
///         statement, and does not recompute the statement's bound parameters for this chain.
/// @dev The frame opcodes (TXPARAM 0xb0, FRAMEDATACOPY 0xb2, FRAMEPARAM 0xb3, APPROVE 0xaa) have no Solidity syntax.
///      The constructor deploys four tiny helper contracts holding them. The pool STATICCALLs the readers and
///      DELEGATECALLs the approver, which keeps ADDRESS equal to the pool, as APPROVE requires (EIP-8141).
contract LabPool {
    address internal constant ENTRY_POINT = address(0xaa);
    uint256 internal constant MODE_SENDER = 2;
    uint256 internal constant APPROVE_EXECUTION_AND_PAYMENT = 3;
    /// @dev The proven value counts lab units; one unit pays VALUE_SCALE wei so a fixture value covers gas.
    uint256 public constant VALUE_SCALE = 1e10;
    /// @dev The smallest budgets the settle frame may carry, so it cannot be starved into a revert after approval:
    ///      execution for the code, state gas for two fresh slots (spent and owed, 97,920 each under EIP-8037).
    uint256 public constant MIN_SETTLE_GAS = 60_000;
    uint256 public constant MIN_SETTLE_STATE_GAS = 195_840;
    /// @dev Gas forwarded to the recipient: enough for an account to accept ETH, too little to burn the frame.
    uint256 public constant PAYOUT_GAS = 30_000;

    uint256 internal constant TX_MAX_FEE = 0x04;
    uint256 internal constant TX_FRAME_COUNT = 0x09;
    uint256 internal constant TX_CURRENT_FRAME = 0x0a;
    uint256 internal constant FP_TARGET = 0x00;
    uint256 internal constant FP_GAS = 0x01;
    uint256 internal constant FP_MODE = 0x02;
    uint256 internal constant FP_FLAGS = 0x03;
    uint256 internal constant FP_VALUE = 0x08;
    uint256 internal constant FP_STATE_GAS = 0x09;

    IHonkVerifier public immutable verifier;
    bytes32 public immutable root;
    address internal immutable txParamReader;
    address internal immutable frameParamReader;
    address internal immutable frameDataReader;
    address internal immutable approver;

    mapping(bytes32 nullifier => bool) public spent;
    mapping(bytes32 statement => bool) public recorded;
    mapping(address recipient => uint256) public owed;

    event Withdrawn(bytes32 indexed nullifier, address indexed recipient, uint256 paid, uint256 fee);
    event Recorded(bytes32 indexed statement, bytes32 indexed nullifier);
    event Owed(bytes32 indexed nullifier, address indexed recipient, uint256 amount);

    error NotEntryPoint();
    error NotSelf();
    error UnknownRoot(bytes32 root);
    error NonCanonicalRecipient();
    error AlreadySpent(bytes32 nullifier);
    error FeeTooHigh(uint256 fee, uint256 amount);
    error MaxFeeAboveFee(uint256 maxFee, uint256 fee);
    error BadFrameShape(uint256 code);
    error SettleMismatch();
    error InvalidProof();
    error NotRecorded(bytes32 statement);
    error PaymentFailed();
    error HelperFailed();

    constructor(IHonkVerifier verifier_, bytes32 root_) payable {
        verifier = verifier_;
        root = root_;
        txParamReader = _deploy(hex"5f35b05f5260205ff3");
        frameParamReader = _deploy(hex"5f35602035b35f5260205ff3");
        frameDataReader = _deploy(hex"60045f35b35f35815f5fb25ff3");
        approver = _deploy(hex"5f355f5faa");
    }

    receive() external payable {}

    /// @notice Ordinary withdraw: any account pays the gas, the recipient gets the whole value.
    function withdraw(bytes calldata proof, bytes32[] calldata pis) external {
        (bytes32 nullifier, address recipient, uint256 amount) = _statement(pis, 0);
        _verify(proof, pis);
        spent[nullifier] = true;
        _pay(recipient, amount);
        emit Withdrawn(nullifier, recipient, amount, 0);
    }

    /// @notice VERIFY frame of a self-paid withdraw (pool is the frame transaction sender). Static: it checks the
    ///         proof, the spent set and the whole frame list, then approves execution and payment. The nullifier is
    ///         marked later, by the SENDER frame it binds (settleNaive or settleSafe).
    function validateSelfPay(bytes calldata proof, bytes32[] calldata pis, uint256 fee, bool safe) external {
        if (msg.sender != ENTRY_POINT) revert NotEntryPoint();
        (bytes32 nullifier, address recipient, uint256 amount) = _statement(pis, fee);
        bytes memory settle = safe
            ? abi.encodeCall(this.settleSafe, (nullifier, recipient, amount - fee, fee))
            : abi.encodeCall(this.settleNaive, (nullifier, recipient, amount - fee, fee));
        _requireTwoFrames(fee, settle);
        _verify(proof, pis);
        _approve();
    }

    /// @notice VERIFY frame of a self-paid withdraw whose proof was verified and recorded earlier by record().
    ///         It does no proof work, so its execution fits a small validation budget.
    function validateRecorded(bytes32[] calldata pis, uint256 fee) external {
        if (msg.sender != ENTRY_POINT) revert NotEntryPoint();
        (bytes32 nullifier, address recipient, uint256 amount) = _statement(pis, fee);
        bytes32 statement = keccak256(abi.encode(pis));
        if (!recorded[statement]) revert NotRecorded(statement);
        _requireTwoFrames(fee, abi.encodeCall(this.settleSafe, (nullifier, recipient, amount - fee, fee)));
        _approve();
    }

    /// @notice Verify a statement and record it for a later validateRecorded. Any account pays.
    function record(bytes calldata proof, bytes32[] calldata pis) external {
        _statement(pis, 0);
        _verify(proof, pis);
        bytes32 statement = keccak256(abi.encode(pis));
        recorded[statement] = true;
        emit Recorded(statement, pis[8]);
    }

    /// @notice SENDER frame that marks the nullifier and pays, reverting the frame if the payment fails.
    function settleNaive(bytes32 nullifier, address recipient, uint256 payout, uint256 fee) external {
        if (msg.sender != address(this)) revert NotSelf();
        if (spent[nullifier]) revert AlreadySpent(nullifier);
        spent[nullifier] = true;
        _pay(recipient, payout);
        emit Withdrawn(nullifier, recipient, payout, fee);
    }

    /// @notice SENDER frame that marks the nullifier first and never reverts on a failed payment: the amount is
    ///         owed to the recipient instead, so a spent mark cannot be undone by the recipient.
    function settleSafe(bytes32 nullifier, address recipient, uint256 payout, uint256 fee) external {
        if (msg.sender != address(this)) revert NotSelf();
        if (spent[nullifier]) revert AlreadySpent(nullifier);
        spent[nullifier] = true;
        (bool ok, ) = recipient.call{value: payout, gas: PAYOUT_GAS}("");
        if (!ok) {
            owed[recipient] += payout;
            emit Owed(nullifier, recipient, payout);
        } else {
            emit Withdrawn(nullifier, recipient, payout, fee);
        }
    }

    /// @notice DEFAULT frame that verifies, marks, pays and approves in one stateful frame. Valid only while
    ///         EIP-8141 lets approval scope flags sit on DEFAULT frames (ethereum/EIPs#12907 removes that).
    function withdrawAtomic(bytes calldata proof, bytes32[] calldata pis, uint256 fee) external {
        if (msg.sender != ENTRY_POINT) revert NotEntryPoint();
        (bytes32 nullifier, address recipient, uint256 amount) = _statement(pis, fee);
        if (_txParam(TX_CURRENT_FRAME) != 0 || _txParam(TX_FRAME_COUNT) != 1) revert BadFrameShape(1);
        uint256 maxFee = _txParam(TX_MAX_FEE);
        if (maxFee > fee) revert MaxFeeAboveFee(maxFee, fee);
        _verify(proof, pis);
        spent[nullifier] = true;
        _pay(recipient, amount - fee);
        emit Withdrawn(nullifier, recipient, amount - fee, fee);
        _approve();
    }

    function _statement(
        bytes32[] calldata pis,
        uint256 fee
    ) internal view returns (bytes32 nullifier, address recipient, uint256 amount) {
        if (pis.length != 18) revert BadFrameShape(0);
        if (pis[9] != root) revert UnknownRoot(pis[9]);
        if (uint256(pis[6]) >> 160 != 0) revert NonCanonicalRecipient();
        nullifier = pis[8];
        if (spent[nullifier]) revert AlreadySpent(nullifier);
        recipient = address(uint160(uint256(pis[6])));
        amount = uint256(pis[7]) * VALUE_SCALE;
        if (fee > amount) revert FeeTooHigh(fee, amount);
    }

    /// @dev The transaction is exactly [this VERIFY frame, one SENDER frame at the pool]; the SENDER frame carries
    ///      no value and no flags, has at least MIN_SETTLE_GAS and MIN_SETTLE_STATE_GAS, and its data is exactly
    ///      `settle`. MAX_FEE <= fee.
    function _requireTwoFrames(uint256 fee, bytes memory settle) internal view {
        if (_txParam(TX_CURRENT_FRAME) != 0 || _txParam(TX_FRAME_COUNT) != 2) revert BadFrameShape(2);
        uint256 maxFee = _txParam(TX_MAX_FEE);
        if (maxFee > fee) revert MaxFeeAboveFee(maxFee, fee);
        if (_frameParam(FP_MODE, 1) != MODE_SENDER) revert BadFrameShape(3);
        if (_frameParam(FP_TARGET, 1) != uint256(uint160(address(this)))) revert BadFrameShape(4);
        if (_frameParam(FP_FLAGS, 1) != 0 || _frameParam(FP_VALUE, 1) != 0) revert BadFrameShape(5);
        if (_frameParam(FP_GAS, 1) < MIN_SETTLE_GAS) revert BadFrameShape(6);
        if (_frameParam(FP_STATE_GAS, 1) < MIN_SETTLE_STATE_GAS) revert BadFrameShape(7);
        if (keccak256(_frameData(1)) != keccak256(settle)) revert SettleMismatch();
    }

    function _verify(bytes calldata proof, bytes32[] calldata pis) internal view {
        if (!verifier.verify(proof, pis)) revert InvalidProof();
    }

    function _pay(address to, uint256 amount) internal {
        (bool ok, ) = to.call{value: amount}("");
        if (!ok) revert PaymentFailed();
    }

    function _approve() internal {
        (bool ok, ) = approver.delegatecall(abi.encode(APPROVE_EXECUTION_AND_PAYMENT));
        if (!ok) revert HelperFailed();
    }

    function _txParam(uint256 param) internal view returns (uint256) {
        (bool ok, bytes memory out) = txParamReader.staticcall(abi.encode(param));
        if (!ok || out.length != 32) revert HelperFailed();
        return abi.decode(out, (uint256));
    }

    function _frameParam(uint256 param, uint256 index) internal view returns (uint256) {
        (bool ok, bytes memory out) = frameParamReader.staticcall(abi.encode(param, index));
        if (!ok || out.length != 32) revert HelperFailed();
        return abi.decode(out, (uint256));
    }

    function _frameData(uint256 index) internal view returns (bytes memory out) {
        bool ok;
        (ok, out) = frameDataReader.staticcall(abi.encode(index));
        if (!ok) revert HelperFailed();
    }

    function _deploy(bytes memory runtime) internal returns (address addr) {
        bytes memory init = abi.encodePacked(hex"60", uint8(runtime.length), hex"600a5f3960", uint8(runtime.length), hex"5ff3", runtime);
        assembly {
            addr := create(0, add(init, 0x20), mload(init))
        }
        if (addr == address(0) || addr.code.length != runtime.length) revert HelperFailed();
    }
}
