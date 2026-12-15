// SPDX-License-Identifier: MIT
pragma solidity ^0.8.24;

/// @title SlhDsaSha2
/// @notice SLH-DSA (FIPS 205) signature verification for the SHA2 parameter sets of security category 1:
///         SLH-DSA-SHA2-128s and SLH-DSA-SHA2-128f. Pure SLH-DSA (Algorithm 24 slh_verify), HashSLH-DSA with a
///         caller-supplied pre-hash (Algorithm 25 hash_slh_verify), and the internal function (Algorithm 20
///         slh_verify_internal) are offered. Checked against NIST's ACVP sigVer vectors (test/vectors/slh-dsa).
/// @dev Why only these two sets: every hash of the category-1 SHA2 sets (F, H, T_l, H_msg via MGF1) is SHA-256, which
///      the EVM has as a precompile (address 0x02). The 192 and 256 sets use SHA-512 for H, T_l and H_msg, and the
///      SHAKE sets use SHAKE256: neither has a precompile, and the EVM's KECCAK256 opcode cannot compute SHAKE (other
///      padding, fixed output), so those sets would need the Keccak-f permutation or SHA-512 in EVM code.
///
///      Every n-byte value (n = 16) is held left-aligned in a 32-byte word with its low 16 bytes zero. The compressed
///      address ADRSc (22 bytes, FIPS 205 section 11.2) is held as a 176-bit integer:
///        layer << 168 | tree (low 64 bits) << 104 | type << 96 | keypair << 64 | chain or height << 32 | hash or index
///      F, H and T_l hash  PK.seed || 0^48 || ADRSc || input  with SHA-256 and keep the first 16 bytes.
///
///      A wrong signature never reverts; it returns false. A signature of the wrong length returns false.
library SlhDsaSha2 {
    /// @notice The parameters that differ between the two sets (n = 16, w = 16, len = 35 are shared).
    struct Params {
        uint256 h; // total tree height
        uint256 d; // hypertree layers
        uint256 hp; // height of each XMSS tree (h / d)
        uint256 a; // FORS tree height
        uint256 k; // FORS trees
        uint256 m; // H_msg output bytes
        uint256 sigLen; // signature bytes: n * (1 + k * (1 + a) + h + d * len)
    }

    uint256 internal constant N = 16;
    uint256 internal constant LEN = 35;
    uint256 internal constant PK_BYTES = 32;

    uint256 private constant HI = 0xffffffffffffffffffffffffffffffff00000000000000000000000000000000;
    uint256 private constant NIB = 0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f;
    uint256 private constant LANE16 = 0x00ff00ff00ff00ff00ff00ff00ff00ff00ff00ff00ff00ff00ff00ff00ff00ff;
    uint256 private constant ONES16 = 0x0001000100010001000100010001000100010001000100010001000100010001;

    /// @notice SLH-DSA-SHA2-128s: small signatures (7,856 bytes), fewer hashes to verify.
    function sha2_128s() internal pure returns (Params memory) {
        return Params({h: 63, d: 7, hp: 9, a: 12, k: 14, m: 30, sigLen: 7856});
    }

    /// @notice SLH-DSA-SHA2-128f: fast signing, larger signatures (17,088 bytes) and more hashes to verify.
    function sha2_128f() internal pure returns (Params memory) {
        return Params({h: 66, d: 22, hp: 3, a: 6, k: 33, m: 34, sigLen: 17088});
    }

    /// @notice Pure SLH-DSA verification (FIPS 205 Algorithm 24): M' = 0x00 || |ctx| || ctx || M.
    /// @param pk The 32-byte public key PK.seed || PK.root.
    /// @param ctx The context string, at most 255 bytes (empty for none).
    function verify(Params memory p, bytes32 pk, bytes calldata message, bytes calldata ctx, bytes calldata sig)
        internal
        view
        returns (bool)
    {
        if (ctx.length > 255) return false;
        return verifyInternal(p, pk, abi.encodePacked(uint8(0), uint8(ctx.length), ctx, message), sig);
    }

    /// @notice HashSLH-DSA verification (FIPS 205 Algorithm 25) with the pre-hash done by the caller:
    ///         M' = 0x01 || |ctx| || ctx || OID || PH(M).
    /// @param oid The 11-byte DER OID of the pre-hash function (06 09 60 86 48 01 65 03 04 02 xx).
    /// @param ph The pre-hash PH(M), in the length that function outputs. Nothing here checks that `ph` was computed
    ///        honestly from some message: the signature binds `oid` and `ph`, so the caller must hash the message it
    ///        cares about itself (or trust whoever did).
    function verifyPreHashed(
        Params memory p,
        bytes32 pk,
        bytes11 oid,
        bytes calldata ph,
        bytes calldata ctx,
        bytes calldata sig
    ) internal view returns (bool) {
        if (ctx.length > 255) return false;
        return verifyInternal(p, pk, abi.encodePacked(uint8(1), uint8(ctx.length), ctx, oid, ph), sig);
    }

    /// @notice slh_verify_internal (FIPS 205 Algorithm 20) over an already-formatted message M'.
    function verifyInternal(Params memory p, bytes32 pk, bytes memory mPrime, bytes calldata sig)
        internal
        view
        returns (bool)
    {
        if (sig.length != p.sigLen) return false;
        bytes16 r = bytes16(sig[0:16]);
        bytes16 seed = bytes16(pk);
        // H_msg(R, PK.seed, PK.root, M) = MGF1-SHA-256(R || PK.seed || SHA-256(R || PK.seed || PK.root || M), m)
        bytes32 inner = sha256(abi.encodePacked(r, pk, mPrime));
        bytes32 d0 = sha256(abi.encodePacked(r, seed, inner, uint32(0)));
        bytes32 d1 = p.m > 32 ? sha256(abi.encodePacked(r, seed, inner, uint32(1))) : bytes32(0);
        return _verifyDigest(p, pk, sig, d0, d1);
    }

    /// @dev Splits the digest into FORS indices, tree and leaf index, then checks FORS and the hypertree.
    function _verifyDigest(Params memory p, bytes32 pk, bytes calldata sig, bytes32 d0, bytes32 d1)
        private
        view
        returns (bool)
    {
        (uint256 idxTree, uint256 idxLeaf) = _indices(p, d0, d1);
        bytes32 pkFors = _fors(p, pk, sig, idxTree, idxLeaf);
        return _hypertree(p, pk, sig, pkFors, idxTree, idxLeaf);
    }

    /// @dev Leaves the m-byte digest at mload(0x40) (unallocated scratch, read by _fors) and returns idx_tree and
    ///      idx_leaf: after the ceil(k * a / 8) bytes of FORS indices come ceil((h - h') / 8) bytes of tree index
    ///      and ceil(h' / 8) bytes of leaf index, each read big-endian and reduced mod 2^(h - h') and 2^h'.
    function _indices(Params memory p, bytes32 d0, bytes32 d1) private pure returns (uint256 idxTree, uint256 idxLeaf) {
        uint256 mdLen = (p.k * p.a + 7) / 8;
        uint256 treeBits = p.h - p.hp;
        uint256 treeBytes = (treeBits + 7) / 8;
        uint256 hp = p.hp;
        assembly ("memory-safe") {
            let dm := mload(0x40)
            mstore(dm, d0)
            mstore(add(dm, 0x20), d1)
            idxTree := and(shr(sub(256, shl(3, treeBytes)), mload(add(dm, mdLen))), sub(shl(treeBits, 1), 1))
            let leafBytes := shr(3, add(hp, 7))
            idxLeaf := and(shr(sub(256, shl(3, leafBytes)), mload(add(dm, add(mdLen, treeBytes)))), sub(shl(hp, 1), 1))
        }
    }

    /// @dev fors_pkFromSig (Algorithm 17). Reads the digest left at mload(0x40) by _verifyDigest.
    function _fors(Params memory p, bytes32 pk, bytes calldata sig, uint256 idxTree, uint256 idxLeaf)
        private
        view
        returns (bytes32 pkFors)
    {
        assembly ("memory-safe") {
            function hF(b, adrs, x) -> r {
                mstore(add(b, 0x40), shl(80, adrs))
                mstore(add(b, 0x56), x)
                if iszero(staticcall(gas(), 2, b, 0x66, 0x00, 0x20)) { revert(0, 0) }
                r := and(mload(0x00), HI)
            }
            function hH(b, adrs, l, r) -> o {
                mstore(add(b, 0x40), shl(80, adrs))
                mstore(add(b, 0x56), l)
                mstore(add(b, 0x66), r)
                if iszero(staticcall(gas(), 2, b, 0x76, 0x00, 0x20)) { revert(0, 0) }
                o := and(mload(0x00), HI)
            }

            // Up one FORS tree from the leaf value at `sp`: a auth nodes follow it in the signature.
            function forsRoot(b, sp, base, ti, idx, a) -> node {
                node := hF(b, or(base, ti), and(calldataload(sp), HI))
                for { let j := 0 } lt(j, a) { j := add(j, 1) } {
                    sp := add(sp, 16)
                    ti := shr(1, ti)
                    let auth := and(calldataload(sp), HI)
                    let ad := or(or(base, shl(32, add(j, 1))), ti)
                    switch and(shr(j, idx), 1)
                    case 0 { node := hH(b, ad, node, auth) }
                    default { node := hH(b, ad, auth, node) }
                }
            }

            let dm := mload(0x40)
            let b := add(dm, 0x60)
            let t := add(b, 0xa0)
            mstore(b, and(pk, HI))
            mstore(add(b, 0x20), 0)
            mstore(t, and(pk, HI))
            mstore(add(t, 0x20), 0)

            let a := mload(add(p, 0x60))
            let k := mload(add(p, 0x80))
            // FORS_TREE address (type 3) with the key pair; FORS_ROOTS (type 4) for the compression.
            let base := or(or(shl(104, idxTree), shl(96, 3)), shl(64, idxLeaf))
            mstore(add(t, 0x40), shl(80, or(or(shl(104, idxTree), shl(96, 4)), shl(64, idxLeaf))))

            let sp := add(sig.offset, 16)
            for { let i := 0 } lt(i, k) { i := add(i, 1) } {
                let bit := mul(i, a)
                let idx := and(shr(sub(256, add(and(bit, 7), a)), mload(add(dm, shr(3, bit)))), sub(shl(a, 1), 1))
                mstore(add(t, add(0x56, shl(4, i))), forsRoot(b, sp, base, or(shl(a, i), idx), idx, a))
                sp := add(sp, shl(4, add(a, 1)))
            }
            if iszero(staticcall(gas(), 2, t, add(0x56, shl(4, k)), 0x00, 0x20)) { revert(0, 0) }
            pkFors := and(mload(0x00), HI)
        }
    }

    /// @dev ht_verify (Algorithm 13) with xmss_pkFromSig (Algorithm 11) and wots_pkFromSig (Algorithm 8).
    function _hypertree(Params memory p, bytes32 pk, bytes calldata sig, bytes32 node, uint256 idxTree, uint256 idxLeaf)
        private
        view
        returns (bool ok)
    {
        assembly ("memory-safe") {
            function hF(b, adrs, x) -> r {
                mstore(add(b, 0x40), shl(80, adrs))
                mstore(add(b, 0x56), x)
                if iszero(staticcall(gas(), 2, b, 0x66, 0x00, 0x20)) { revert(0, 0) }
                r := and(mload(0x00), HI)
            }
            function hH(b, adrs, l, r) -> o {
                mstore(add(b, 0x40), shl(80, adrs))
                mstore(add(b, 0x56), l)
                mstore(add(b, 0x66), r)
                if iszero(staticcall(gas(), 2, b, 0x76, 0x00, 0x20)) { revert(0, 0) }
                o := and(mload(0x00), HI)
            }
            // WOTS+ checksum: 32 message nibbles, csum = 480 - their sum. FIPS 205 shifts it left 4 and reads 3
            // nibbles, so digits 32..34 are csum's nibbles 2, 1, 0 (Algorithm 8 with lg_w = 4, len2 = 3).
            function checksum(msg) -> c {
                let x1 := add(and(msg, NIB), and(shr(4, msg), NIB))
                let x2 := add(and(x1, LANE16), and(shr(8, x1), LANE16))
                c := sub(480, shr(240, mul(x2, ONES16)))
            }
            // wots_pkFromSig: finish the 35 chains from the signed digits, compress the ends with T_len.
            function wotsPk(b, t, sp, msg, kp) -> out {
                mstore(add(t, 0x40), shl(80, or(kp, shl(96, 1)))) // WOTS_PK (type 1)
                let csum := checksum(msg)
                let dg := msg
                for { let i := 0 } lt(i, 35) { i := add(i, 1) } {
                    let dd
                    switch lt(i, 32)
                    case 1 {
                        dd := shr(252, dg)
                        dg := shl(4, dg)
                    }
                    default { dd := and(shr(shl(2, sub(34, i)), csum), 15) }
                    let x := and(calldataload(add(sp, shl(4, i))), HI)
                    // F inlined (this loop is about 85% of all hashes): the ADRSc word is kept pre-shifted, one
                    // hash address step is 1 << 80 in it.
                    let aw := shl(80, or(or(kp, shl(32, i)), dd))
                    let end := shl(80, or(or(kp, shl(32, i)), 15))
                    for {} lt(aw, end) { aw := add(aw, 0x100000000000000000000) } {
                        mstore(add(b, 0x40), aw)
                        mstore(add(b, 0x56), x)
                        if iszero(staticcall(gas(), 2, b, 0x66, 0x00, 0x20)) { revert(0, 0) }
                        x := and(mload(0x00), HI)
                    }
                    mstore(add(t, add(0x56, shl(4, i))), x)
                }
                if iszero(staticcall(gas(), 2, t, 0x286, 0x00, 0x20)) { revert(0, 0) } // 0x56 + 35 * 16
                out := and(mload(0x00), HI)
            }
            // xmss_pkFromSig's second half: from the WOTS+ key up h' levels (TREE type 2, key pair cleared).
            function xmssRoot(b, sp, wpk, tb, leaf, hp) -> out {
                out := wpk
                let ti := leaf
                for { let j := 0 } lt(j, hp) { j := add(j, 1) } {
                    let auth := and(calldataload(add(sp, shl(4, j))), HI)
                    ti := shr(1, ti)
                    let ad := or(or(tb, shl(32, add(j, 1))), ti)
                    switch and(shr(j, leaf), 1)
                    case 0 { out := hH(b, ad, out, auth) }
                    default { out := hH(b, ad, auth, out) }
                }
            }

            let b := add(mload(0x40), 0x60)
            let t := add(b, 0xa0)
            let d := mload(add(p, 0x20))
            let hp := mload(add(p, 0x40))
            // R, then k FORS trees of 1 + a values each.
            let sp := add(sig.offset, shl(4, add(1, mul(mload(add(p, 0x80)), add(1, mload(add(p, 0x60)))))))
            for { let j := 0 } lt(j, d) { j := add(j, 1) } {
                if j {
                    idxLeaf := and(idxTree, sub(shl(hp, 1), 1))
                    idxTree := shr(hp, idxTree)
                }
                let lb := or(shl(168, j), shl(104, idxTree))
                node := wotsPk(b, t, sp, node, or(lb, shl(64, idxLeaf)))
                sp := add(sp, 560) // 35 * 16
                node := xmssRoot(b, sp, node, or(lb, shl(96, 2)), idxLeaf, hp)
                sp := add(sp, shl(4, hp))
            }
            ok := eq(node, shl(128, pk))
        }
    }
}
