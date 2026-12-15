// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";

/// The verifier is vendored from slh-dsa-sha2-128s-evm
/// (src/SlhDsaSha2_128sVerifier.COMMIT), where its tests, its gas bound and
/// the Lean proofs of its word arithmetic live. This pins the build to the
/// code tested there: the hash is upstream's test_BuildPinned. A new
/// upstream commit comes with this hash, the wallet's pinned artifacts (make
/// check-artifacts) and the deployment entry's VERIFY_GAS_BOUND, together.
contract VerifierPinnedTest is Base {
    function test_BuildPinned() public view {
        assertEq(
            keccak256(address(slh).code),
            0xdd5833af7ae42b0a91c722d7f566c84f48cf295d68c70a3ee440567e72f59b15,
            "the verifier's bytecode isn't the pinned upstream build"
        );
        assertFalse(slh.validKey(new bytes(31)));
        assertTrue(slh.validKey(new bytes(32)));
        assertTrue(slh.validKey(new bytes(287)));
        assertFalse(slh.validKey(new bytes(288)));
        assertEq(slh.VERIFY_GAS_BOUND(), 950_000);
    }

    /// circl's signature under the account's context verifies with the
    /// account's key (the public key, then that context), and is refused for
    /// another digest, with the bare public key (the empty context) and with
    /// a key carrying another context.
    function test_AccountContext() public {
        bytes memory seed =
            hex"070707070707070707070707070707070707070707070707070707070707070707070707070707070707070707070707";
        bytes memory pk = slhPk(seed);
        bytes memory key = accountKey(seed);
        assertEq(key.length, 51);
        bytes32 d = keccak256("account context");
        bytes memory sig = slhSign(seed, d);
        assertEq(slh.verify(key, d, sig), bytes4(0x024ad318));
        assertEq(slh.verify(key, ~d, sig), bytes4(0xffffffff));
        assertEq(slh.verify(pk, d, sig), bytes4(0xffffffff));
        assertEq(slh.verify(bytes.concat(pk, "parallax/account/v2"), d, sig), bytes4(0xffffffff));
    }
}
