// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {VmSafe} from "forge-std/Vm.sol";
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

    // ---- Every byte of the signature, every bit of the key and digest ----
    //
    // A verifier that never reads some signature bytes, or compares only part
    // of the root, would still accept these, and a sample of mutations would
    // likely miss it. SLH-DSA-SHA2-128s lays the 7,856 bytes out as R (16),
    // FORS (14 trees of 13 nodes of 16 bytes: 2,912), then 7 hypertree
    // layers of a WOTS+ signature (35 x 16) and an authentication path
    // (9 x 16): 704 bytes each. Split by section so the runs go in parallel.

    uint256 constant FORS_END = 16 + 2912;
    uint256 constant LAYER = 704;

    function test_EveryByte_R_ForsFirstHalf() public {
        _flipEveryByte(0, 1472);
    }

    function test_EveryByte_ForsSecondHalf() public {
        _flipEveryByte(1472, FORS_END);
    }

    function test_EveryByte_Layer0() public {
        _flipEveryByte(FORS_END, FORS_END + LAYER);
    }

    function test_EveryByte_Layer1() public {
        _flipEveryByte(FORS_END + LAYER, FORS_END + 2 * LAYER);
    }

    function test_EveryByte_Layer2() public {
        _flipEveryByte(FORS_END + 2 * LAYER, FORS_END + 3 * LAYER);
    }

    function test_EveryByte_Layer3() public {
        _flipEveryByte(FORS_END + 3 * LAYER, FORS_END + 4 * LAYER);
    }

    function test_EveryByte_Layer4() public {
        _flipEveryByte(FORS_END + 4 * LAYER, FORS_END + 5 * LAYER);
    }

    function test_EveryByte_Layer5() public {
        _flipEveryByte(FORS_END + 5 * LAYER, FORS_END + 6 * LAYER);
    }

    function test_EveryByte_Layer6() public {
        _flipEveryByte(FORS_END + 6 * LAYER, 7856);
        assertEq(FORS_END + 7 * LAYER, 7856, "layout");
    }

    /// Flips one bit of each byte in [from, to), a different bit from one
    /// byte to the next, and checks each signature is refused.
    function _flipEveryByte(uint256 from, uint256 to) internal {
        bytes memory pk = slhPk(seed);
        bytes32 d = keccak256("every byte");
        bytes memory sig = slhSign(seed, d);
        assertEq(slh.verify(pk, d, sig), MAGIC);
        // About a million gas a verify: past the per-test limit unmetered.
        vm.pauseGasMetering();
        for (uint256 i = from; i < to; ++i) {
            bytes1 bit = bytes1(uint8(1) << (i % 8));
            sig[i] ^= bit;
            if (slh.verify(pk, d, sig) != INVALID) {
                fail(string.concat("accepted with byte ", vm.toString(i), " changed"));
            }
            sig[i] ^= bit;
        }
        vm.resumeGasMetering();
        assertEq(slh.verify(pk, d, sig), MAGIC, "signature restored");
    }

    /// Each of the key's 256 bits. A flip in PK.root leaves every hash the
    /// signature computes unchanged, so only a full comparison with the
    /// root refuses it.
    function test_EveryKeyBit() public {
        bytes memory pk = slhPk(seed);
        bytes32 d = keccak256("every key bit");
        bytes memory sig = slhSign(seed, d);
        assertEq(slh.verify(pk, d, sig), MAGIC);
        vm.pauseGasMetering();
        for (uint256 i; i < 256; ++i) {
            bytes1 bit = bytes1(uint8(1) << (i % 8));
            pk[i / 8] ^= bit;
            if (slh.verify(pk, d, sig) != INVALID) {
                fail(string.concat("accepted with key bit ", vm.toString(i), " flipped"));
            }
            pk[i / 8] ^= bit;
        }
        vm.resumeGasMetering();
    }

    /// Each of the digest's 256 bits.
    function test_EveryDigestBit() public {
        bytes memory pk = slhPk(seed);
        bytes32 d = keccak256("every digest bit");
        bytes memory sig = slhSign(seed, d);
        assertEq(slh.verify(pk, d, sig), MAGIC);
        vm.pauseGasMetering();
        for (uint256 i; i < 256; ++i) {
            if (slh.verify(pk, d ^ bytes32(uint256(1) << i), sig) != INVALID) {
                fail(string.concat("accepted with digest bit ", vm.toString(i), " flipped"));
            }
        }
        vm.resumeGasMetering();
    }

    // ---- Against circl, over random keys ----

    /// A random key, digest and randomizer: circl's signature is accepted,
    /// and refused under another key and for another digest. The other tests
    /// sign with one key; this one varies PK.seed and PK.root, the tree and
    /// leaf indices and every chain length.
    /// forge-config: default.fuzz.runs = 16
    /// forge-config: ci.fuzz.runs = 256
    function testFuzz_RandomKeysAgreeWithCircl(bytes32 s0, bytes16 s1, bytes32 d, bytes16 r) public {
        bytes memory s = abi.encodePacked(s0, s1);
        bytes memory pk = slhPk(s);
        string[] memory cmd = new string[](5);
        cmd[0] = PQSIGN;
        cmd[1] = "sign";
        cmd[2] = vm.toString(s);
        cmd[3] = vm.toString(abi.encodePacked(d));
        cmd[4] = vm.toString(abi.encodePacked(r));
        bytes memory sig = vm.ffi(cmd);
        assertEq(sig.length, 7856);
        assertEq(slh.verify(pk, d, sig), MAGIC, "circl's signature refused");
        assertEq(slh.verify(slhPk(abi.encodePacked(~s0, s1)), d, sig), INVALID, "another key");
        assertEq(slh.verify(pk, ~d, sig), INVALID, "another digest");
    }

    // ---- Stateless ----

    /// verify calls nothing but the SHA-256 precompile (0x02), touches no
    /// storage, and answers the same whatever the block and transaction.
    /// script/check_opcodes.py refuses the opcodes that could read state;
    /// this checks what one verification actually does.
    function test_StatelessAndPrecompileOnly() public {
        bytes memory pk = slhPk(seed);
        bytes32 d = keccak256("stateless");
        bytes memory sig = slhSign(seed, d);
        bytes memory bad = bytes.concat(sig);
        bad[100] ^= 0x01;
        for (uint256 round; round < 2; ++round) {
            if (round == 1) {
                vm.roll(block.number + 1_000_003);
                vm.warp(block.timestamp + 86_400 * 365);
                vm.chainId(2110);
                vm.coinbase(address(0xC0FFEE));
                vm.difficulty(7);
                vm.txGasPrice(123 gwei);
            }
            vm.startStateDiffRecording();
            bytes4 good = slh.verify(pk, d, sig);
            bytes4 refused = slh.verify(pk, d, bad);
            VmSafe.AccountAccess[] memory acc = vm.stopAndReturnStateDiff();
            assertEq(good, MAGIC);
            assertEq(refused, INVALID);
            uint256 precompileCalls;
            for (uint256 i; i < acc.length; ++i) {
                assertEq(acc[i].storageAccesses.length, 0, "storage touched");
                if (acc[i].kind == VmSafe.AccountAccessKind.Resume) continue;
                assertEq(uint8(acc[i].kind), uint8(VmSafe.AccountAccessKind.StaticCall), "not a STATICCALL");
                if (acc[i].account == address(2)) {
                    assertEq(acc[i].accessor, address(slh), "precompile called by another");
                    precompileCalls++;
                } else {
                    assertEq(acc[i].account, address(slh), "called another contract");
                }
            }
            assertGt(precompileCalls, 1000, "hashes not through 0x02");
        }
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
