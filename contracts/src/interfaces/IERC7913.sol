// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

/// @notice ERC-7913 signature verifier, plus this project's validKey()
///         extension (docs/virtual-sphincsplus-spec.md §8).
interface IERC7913SignatureVerifier {
    /// @return 0x024ad318 (this function's selector) if `signature` is valid
    ///         for `hash` under `key`, anything else otherwise.
    function verify(bytes calldata key, bytes32 hash, bytes calldata signature) external view returns (bytes4);
}

interface IKeyCheck {
    /// @return Whether verify takes `key`: for the SLH-DSA verifier, a key
    ///         of 32 to 287 bytes (PK.seed || PK.root || ctx).
    function validKey(bytes calldata key) external pure returns (bool);
}
