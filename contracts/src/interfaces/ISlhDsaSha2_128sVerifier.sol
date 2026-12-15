// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {IERC7913SignatureVerifier, IKeyLength} from "./IERC7913.sol";

/// @notice The SLH-DSA-SHA2-128s verifier (src/SlhDsaSha2_128sVerifier.yul,
///         docs/virtual-sphincsplus-spec.md §8).
interface ISlhDsaSha2_128sVerifier is IERC7913SignatureVerifier, IKeyLength {
    /// @return The worst-case gas of verify, measured with every WOTS+ chain
    ///         forced to its full length (test/VerifierGas.t.sol).
    function VERIFY_GAS_BOUND() external pure returns (uint256);

    /// @notice slh_verify_internal (FIPS 205 Algorithm 20) over any M', for
    ///         testing against NIST's vectors. Accounts call only verify.
    /// @return Whether `signature` (7,856 bytes) verifies for `mPrime` under `pk`.
    function verifyInternal(bytes32 pk, bytes calldata mPrime, bytes calldata signature) external view returns (bool);
}
