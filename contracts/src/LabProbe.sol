// SPDX-License-Identifier: MIT OR Apache-2.0
pragma solidity 0.8.28;

/// @title LabProbe
/// @notice Test helper: calls a target as an outside account and logs whether the call succeeded and its return or
///         revert data, so a harness can read which check refused an ordinary transaction.
contract LabProbe {
    event Called(bool ok, bytes ret);

    function probe(address target, bytes calldata data) external {
        (bool ok, bytes memory ret) = target.call(data);
        emit Called(ok, ret);
    }
}
