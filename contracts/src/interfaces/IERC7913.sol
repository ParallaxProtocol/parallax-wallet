// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

/// @notice ERC-7913 signature verifier, plus this project's keyLength()
///         extension (docs/virtual-sphincsplus-spec.md §8).
interface IERC7913SignatureVerifier {
    /// @return 0x024ad318 (this function's selector) if `signature` is valid
    ///         for `hash` under `key`, anything else otherwise.
    function verify(bytes calldata key, bytes32 hash, bytes calldata signature) external view returns (bytes4);
}

interface IKeyLength {
    /// @return The exact length in bytes of a public key this verifier accepts.
    function keyLength() external pure returns (uint256);
}
