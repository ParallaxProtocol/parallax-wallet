// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {SlhDsaSha2} from "../src/vendor/everleaf/SlhDsaSha2.sol";

/// Exposes the library's general pure-mode verification for NIST's vectors.
contract LibHarness {
    function verifyPure(bytes32 pk, bytes calldata m, bytes calldata ctx, bytes calldata sig)
        external
        view
        returns (bool)
    {
        return SlhDsaSha2.verify(SlhDsaSha2.sha2_128s(), pk, m, ctx, sig);
    }
}

/// The SLH-DSA-SHA2-128s verifier (docs/virtual-sphincsplus-spec.md §8, §25 item 1).
contract VerifierTest is Base {
    bytes4 constant MAGIC = 0x024ad318;
    bytes4 constant INVALID = 0xffffffff;

    bytes seed = hex"070707070707070707070707070707070707070707070707070707070707070707070707070707070707070707070707";

    function test_KeyLength() public view {
        assertEq(slh.keyLength(), 32);
    }

    /// The verifier's build is pinned. SlhDsaSha2's _hypertree reads PK.seed
    /// and the digest that _indices and _fors left above the free-memory
    /// pointer, across assembly blocks marked memory-safe. The compiler is free
    /// to reuse that memory in between, and this build (solc 0.8.30, via-IR,
    /// 200 runs, Berlin) happens not to. Another compiler or setting may, and
    /// then every signature would be refused and funds locked. A build whose
    /// hash differs must not ship until those blocks are rewritten to pass the
    /// seed and digest explicitly (or reviewed again) and the ACVP vectors run
    /// on it; then update this hash and the wallet's pinned artifacts together.
    function test_BuildPinned() public view {
        assertEq(
            keccak256(address(slh).code),
            0x4d8ec36c55c92451966e13ed3fccdb92a56b378d4ad72ef1c457dcbd8dce5def,
            "the verifier's bytecode changed"
        );
    }

    /// NIST ACVP sigVer, SLH-DSA-SHA2-128s pure with contexts (tgId 19).
    function test_ACVPSigVer() public {
        LibHarness h = new LibHarness();
        string memory json = vm.readFile("test/vectors/acvp-sigver-sha2-128s.json");
        uint256 n = vm.parseJsonUint(json, ".count");
        assertGt(n, 0);
        uint256 passed;
        for (uint256 i; i < n; ++i) {
            string memory p = string.concat(".tests[", vm.toString(i), "]");
            bytes32 pk = vm.parseJsonBytes32(json, string.concat(p, ".pk"));
            bytes memory m = vm.parseJsonBytes(json, string.concat(p, ".message"));
            bytes memory ctx = vm.parseJsonBytes(json, string.concat(p, ".context"));
            bytes memory sig = vm.parseJsonBytes(json, string.concat(p, ".signature"));
            bool want = vm.parseJsonBool(json, string.concat(p, ".testPassed"));
            assertEq(h.verifyPure(pk, m, ctx, sig), want, string.concat("tc ", vm.toString(i)));
            if (want) passed++;
        }
        assertGt(passed, 0);
        assertLt(passed, n);
    }

    /// circl's signatures with the account's context verify; anything else
    /// returns INVALID without reverting.
    function test_CirclSignatures() public {
        bytes memory pk = slhPk(seed);
        for (uint256 i; i < 3; ++i) {
            bytes32 d = keccak256(abi.encode(i));
            bytes memory sig = slhSign(seed, d);
            assertEq(sig.length, 7856);
            assertEq(slh.verify(pk, d, sig), MAGIC);
            assertEq(slh.verify(pk, keccak256(abi.encode(i + 100)), sig), INVALID, "other digest");
        }
    }

    function test_Malformed() public {
        bytes memory pk = slhPk(seed);
        bytes32 d = keccak256("m");
        bytes memory sig = slhSign(seed, d);
        assertEq(slh.verify(pk, d, sig), MAGIC);
        assertEq(slh.verify(pk, d, ""), INVALID, "empty");
        assertEq(slh.verify(pk, d, _trunc(sig, 7855)), INVALID, "7855 bytes");
        assertEq(slh.verify(pk, d, bytes.concat(sig, hex"00")), INVALID, "7857 bytes");
        assertEq(slh.verify(_trunc(pk, 31), d, sig), INVALID, "31-byte key");
        assertEq(slh.verify(bytes.concat(pk, hex"00"), d, sig), INVALID, "33-byte key");
        assertEq(slh.verify(new bytes(32), d, sig), INVALID, "zero key");
        // A bit flipped in R, in FORS, at each hypertree layer, at the end.
        uint256[9] memory offs = [uint256(0), 16, 2927, 2928, 2928 + 704, 2928 + 704 * 3, 2928 + 704 * 6, 7000, 7855];
        for (uint256 i; i < offs.length; ++i) {
            bytes memory bad = bytes.concat(sig);
            bad[offs[i]] = bad[offs[i]] ^ 0x01;
            assertEq(slh.verify(pk, d, bad), INVALID, string.concat("flip at ", vm.toString(offs[i])));
        }
    }

    function test_OtherContextRefused() public {
        bytes memory pk = slhPk(seed);
        bytes32 d = keccak256("ctx");
        string[] memory cmd = new string[](6);
        cmd[0] = PQSIGN;
        cmd[1] = "sign-ctx";
        cmd[2] = vm.toString(seed);
        cmd[3] = vm.toString(abi.encodePacked(d));
        cmd[4] = vm.toString(bytes("parallax-pq-account/v2"));
        cmd[5] = vm.toString(new bytes(16));
        assertEq(slh.verify(pk, d, vm.ffi(cmd)), INVALID, "v2 context");
        cmd[4] = "0x";
        assertEq(slh.verify(pk, d, vm.ffi(cmd)), INVALID, "empty context");
    }

    /// forge-config: default.fuzz.runs = 32
    /// forge-config: ci.fuzz.runs = 256
    function testFuzz_Mutations(uint16 at, uint8 bit) public {
        // One signature, many single-bit mutations: none verifies.
        bytes memory pk = slhPk(seed);
        bytes32 d = keccak256("fuzz");
        bytes memory sig = slhSign(seed, d);
        uint256 i = bound(at, 0, 7855);
        sig[i] = sig[i] ^ bytes1(uint8(1) << (bit % 8));
        assertEq(slh.verify(pk, d, sig), INVALID);
    }

    function test_Gas() public {
        bytes memory pk = slhPk(seed);
        uint256 total;
        uint256 worst;
        uint256 n = 8;
        for (uint256 i; i < n; ++i) {
            bytes32 d = keccak256(abi.encode("gas", i));
            bytes memory sig = slhSign(seed, d);
            uint256 g = gasleft();
            slh.verify(pk, d, sig);
            g -= gasleft();
            total += g;
            if (g > worst) worst = g;
        }
        emit log_named_uint("verify gas, average", total / n);
        emit log_named_uint("verify gas, worst of sample", worst);
        assertLt(worst, slh.VERIFY_GAS_BOUND(), "a random signature exceeded VERIFY_GAS_BOUND");
    }

    function _trunc(bytes memory b, uint256 n) internal pure returns (bytes memory out) {
        out = new bytes(n);
        for (uint256 i; i < n; ++i) {
            out[i] = b[i];
        }
    }
}
