// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {PQAccount} from "./PQAccount.sol";

/// @title Parallax quantum-safe account factory
/// @notice Deploys PQAccounts with CREATE2 (salt 0) from their keys, so an
///         account's address follows from its keys and verifier
///         (docs/virtual-sphincsplus-spec.md §9.1). No owner, no fee, no state.
/// @dev The wallet treats another person's account as genuine only if this
///      factory's AccountDeployed event names it: a matching code hash alone
///      isn't enough.
contract PQAccountFactory {
    event AccountDeployed(address indexed account, address verifier, bytes pqKey, address ecdsaSigner);

    error FundingFailed();

    /// @notice The address deploy() would give an account.
    function predict(address verifier, bytes calldata pqKey, address ecdsaSigner, uint256 keyGeneration)
        public
        view
        returns (address)
    {
        bytes32 initHash = keccak256(_initCode(verifier, pqKey, ecdsaSigner, keyGeneration));
        return address(uint160(uint256(keccak256(abi.encodePacked(bytes1(0xff), address(this), bytes32(0), initHash)))));
    }

    /// @notice Deploys the account if it doesn't exist yet. Anyone may call
    ///         it; for an existing account it returns its address and does
    ///         nothing else.
    function deploy(address verifier, bytes calldata pqKey, address ecdsaSigner, uint256 keyGeneration)
        public
        returns (address account)
    {
        account = predict(verifier, pqKey, ecdsaSigner, keyGeneration);
        if (account.code.length != 0) return account;
        address created = address(new PQAccount{salt: bytes32(0)}(verifier, pqKey, ecdsaSigner, keyGeneration));
        // CREATE2 is deterministic: anything else is a broken compiler.
        assert(created == account);
        emit AccountDeployed(account, verifier, pqKey, ecdsaSigner);
    }

    /// @notice Deploys the account if needed, then forwards msg.value to it.
    function deployAndFund(address verifier, bytes calldata pqKey, address ecdsaSigner, uint256 keyGeneration)
        external
        payable
        returns (address account)
    {
        account = deploy(verifier, pqKey, ecdsaSigner, keyGeneration);
        if (msg.value != 0) {
            (bool ok,) = account.call{value: msg.value}("");
            if (!ok) revert FundingFailed();
        }
    }

    function _initCode(address verifier, bytes calldata pqKey, address ecdsaSigner, uint256 keyGeneration)
        private
        pure
        returns (bytes memory)
    {
        return abi.encodePacked(type(PQAccount).creationCode, abi.encode(verifier, pqKey, ecdsaSigner, keyGeneration));
    }
}
