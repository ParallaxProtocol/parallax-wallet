// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {IERC7913SignatureVerifier, IKeyLength} from "./interfaces/IERC7913.sol";
import {SlhDsaSha2} from "./vendor/everleaf/SlhDsaSha2.sol";

/// @title SLH-DSA-SHA2-128s verifier for Parallax quantum-safe accounts
/// @notice ERC-7913 verifier for pure SLH-DSA-SHA2-128s (FIPS 205 Algorithm
///         24) over a 32-byte digest, with the fixed context
///         "parallax-pq-account/v1" (docs/virtual-sphincsplus-spec.md §5.1, §8).
///         Stateless and immutable: no storage, no constructor arguments,
///         no owner. Every hash goes through the SHA-256 precompile (0x02).
/// @dev The verification itself is Everleaf's pq-verifiers library
///      (src/vendor/everleaf, MIT), built here for Berlin. A wrong key or
///      signature length, or a signature that doesn't verify, returns
///      0xffffffff; it never reverts on input.
contract SlhDsaSha2_128sVerifier is IERC7913SignatureVerifier, IKeyLength {
    bytes4 internal constant MAGIC = IERC7913SignatureVerifier.verify.selector; // 0x024ad318
    bytes4 internal constant INVALID = 0xffffffff;
    uint256 internal constant KEY_LENGTH = 32;
    uint256 internal constant SIGNATURE_LENGTH = 7856;

    /// @notice FIPS 205 context string: 22 bytes.
    bytes internal constant CONTEXT = "parallax-pq-account/v1";

    /// @notice The worst-case gas of verify(), measured with forced
    ///         worst-case chain lengths (test/VerifierGas.t.sol). Wallets
    ///         and relayers take G from the deployment list's copy of it.
    uint256 public constant VERIFY_GAS_BOUND = 1_570_000;

    function keyLength() external pure returns (uint256) {
        return KEY_LENGTH;
    }

    function verify(bytes calldata key, bytes32 hash, bytes calldata signature) external view returns (bytes4) {
        if (key.length != KEY_LENGTH || signature.length != SIGNATURE_LENGTH) return INVALID;
        bytes32 pk = bytes32(key);
        // M' = 0x00 || |ctx| || ctx || M
        bytes memory mPrime = abi.encodePacked(uint8(0), uint8(CONTEXT.length), CONTEXT, hash);
        return SlhDsaSha2.verifyInternal(SlhDsaSha2.sha2_128s(), pk, mPrime, signature) ? MAGIC : INVALID;
    }
}
