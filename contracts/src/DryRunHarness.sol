// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

/// @title Pre-deployment dry run
/// @notice Never deployed. The wallet places this contract's runtime code
///         at an unused address with an eth_call state override, gives it a
///         balance, and calls run(): it deploys the account through the real
///         listed factory, then runs signed execute calls on it, returning
///         every result without reverting (docs/virtual-sphincsplus-spec.md §16.2 step 3).
///         That exercises the real creation code, constructor, digest, ABI
///         and both signature checks before any funds go in.
contract DryRunHarness {
    struct Result {
        bool ok;
        bytes ret;
    }

    /// @param factory The listed factory.
    /// @param deployCall deployAndFund's calldata.
    /// @param value What deployAndFund forwards to the account.
    /// @param executes execute calldata to run on the account, in order.
    /// @return account What deployAndFund returned (zero if it failed).
    /// @return deployed deployAndFund's raw result.
    /// @return results Each execute's raw result.
    function run(address factory, bytes calldata deployCall, uint256 value, bytes[] calldata executes)
        external
        returns (address account, Result memory deployed, Result[] memory results)
    {
        (deployed.ok, deployed.ret) = factory.call{value: value}(deployCall);
        if (deployed.ok && deployed.ret.length == 32) account = abi.decode(deployed.ret, (address));
        results = new Result[](executes.length);
        if (account == address(0)) return (account, deployed, results);
        for (uint256 i = 0; i < executes.length; ++i) {
            (results[i].ok, results[i].ret) = account.call(executes[i]);
        }
    }
}
