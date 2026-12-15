// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {SlhDsaSha2} from "../src/vendor/everleaf/SlhDsaSha2.sol";

/// slh_verify_internal (FIPS 205 Algorithm 20) over any M', SLH-DSA-SHA2-128s.
/// The deployed verifier fixes M' to the account's context and a 32-byte
/// digest, so NIST's vectors can only reach the code under it through this.
/// Any implementation of that code (the vendored library now, an optimised
/// one later) exposes it here and runs the same vectors.
interface ISlhDsaInternal {
    function verifyInternal(bytes32 pk, bytes calldata mPrime, bytes calldata sig) external view returns (bool);
}

/// The vendored Everleaf library, the code under SlhDsaSha2_128sVerifier.
contract EverleafInternal is ISlhDsaInternal {
    function verifyInternal(bytes32 pk, bytes calldata mPrime, bytes calldata sig) external view returns (bool) {
        return SlhDsaSha2.verifyInternal(SlhDsaSha2.sha2_128s(), pk, mPrime, sig);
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

    string constant ACVP = "../backend/pq/testdata/acvp-sha2-128s.json.gz";

    /// Every SLH-DSA-SHA2-128s vector NIST's ACVP has without a pre-hash:
    /// sigVer (tgId 19 external, 31 internal; valid and invalid) and the
    /// signatures sigGen produced (tgId 19 and 31 deterministic, 55 and 67
    /// randomised; all valid), run through Algorithm 20. An external
    /// vector's M' is built here as Algorithm 24 does (0x00 || |ctx| || ctx || M);
    /// an internal one's message is M' itself.
    function test_ACVP() public {
        _runACVP(new EverleafInternal());
    }

    function _runACVP(ISlhDsaInternal impl) internal {
        uint256 n = abi.decode(_acvp("count"), (uint256));
        // 2 sigVer groups of 14 and 4 sigGen groups of 7: any other count
        // means the file or the script lost or gained some.
        assertEq(n, 56, "ACVP vector count");
        uint256 valid;
        uint256 internalCount;
        for (uint256 i; i < n; ++i) {
            (
                uint256 tcId,
                uint256 tgId,
                bool internalIf,
                bytes32 pk,
                bytes memory ctx,
                bytes memory m,
                bytes memory sig,
                bool want
            ) = abi.decode(_acvp(vm.toString(i)), (uint256, uint256, bool, bytes32, bytes, bytes, bytes, bool));
            bytes memory mPrime = internalIf ? m : abi.encodePacked(uint8(0), uint8(ctx.length), ctx, m);
            assertLe(ctx.length, 255);
            assertEq(
                impl.verifyInternal(pk, mPrime, sig),
                want,
                string.concat("tgId ", vm.toString(tgId), " tcId ", vm.toString(tcId))
            );
            if (want) valid++;
            if (internalIf) internalCount++;
        }
        // 2 + 2 valid sigVer cases, 28 sigGen signatures.
        assertEq(valid, 32, "valid vectors");
        assertEq(internalCount, 28, "internal-interface vectors");
    }

    /// One answer of script/acvp_vector.py: "count", or a vector's index.
    function _acvp(string memory arg) internal returns (bytes memory) {
        string[] memory cmd = new string[](5);
        cmd[0] = "python3";
        cmd[1] = "-I";
        cmd[2] = "script/acvp_vector.py";
        cmd[3] = ACVP;
        cmd[4] = arg;
        return vm.ffi(cmd);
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
