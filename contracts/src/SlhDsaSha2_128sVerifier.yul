// SPDX-License-Identifier: LGPL-3.0-or-later
//
// SLH-DSA-SHA2-128s verifier for Parallax quantum-safe accounts
// (docs/virtual-sphincsplus-spec.md §8): ERC-7913 verify for pure SLH-DSA
// (FIPS 205 Algorithm 24) over a 32-byte digest, with the fixed context
// "parallax-pq-account/v1". Stateless and immutable: no storage, no
// constructor arguments, no owner. Every SHA-256 goes through the 0x02
// precompile, and no other contract is called.
//
//   verify(bytes key, bytes32 hash, bytes signature) view returns (bytes4)
//       0x024ad318 when the signature verifies, otherwise 0xffffffff, also
//       for a key that isn't 32 bytes, a signature that isn't 7,856 bytes,
//       or arguments not ABI-encoded within the calldata. Never reverts on
//       its input.
//   keyLength() pure returns (uint256)              32
//   VERIFY_GAS_BOUND() pure returns (uint256)       the worst case of verify
//   verifyInternal(bytes32 pk, bytes mPrime, bytes signature) view
//       returns (bool)
//       slh_verify_internal (Algorithm 20) over any M', so that NIST's
//       vectors, which use other contexts and messages, run on this code
//       (contracts/test/Verifier.t.sol). The account never calls it.
//
// Written in Yul so every hash costs little more than the precompile call
// itself (208 of the about 245 gas a chain step costs). To that end:
//   - each chain's address is written once, then only its last byte, the
//     hash address, changes from step to step;
//   - a chain's 15 - digit steps run as straight-line blocks of 1, 2, 4 and
//     8 chosen by the bits of that count, and the chain loop handles five
//     chains an iteration;
//   - the FORS trees' 12 levels and the authentication paths' 9 are
//     unrolled;
//   - the hashes take 0 from callvalue(), always 0 here since a call with
//     value reverts, and 32 from returndatasize(), always 32 once a SHA-256
//     has returned: each a gas cheaper than pushing the constant.
// Memory is the verifier's own, at fixed addresses:
//
//   0x000  A: PK.seed (16), zeros (48), ADRSc (22) at 0x40, payload at 0x56
//          (16 or 32 bytes, plus 16 an output or an auth node spills over).
//          F and H hash 0x000..0x066 or 0x076; each output is written back
//          over the payload, so the next hash reads it in place.
//   0x100  T: the same, with up to 560 bytes of payload (plus 16 spilled):
//          the 14 FORS roots for T_k, or a layer's 35 chain ends for T_len.
//   0x3a0  H_msg's input: R (16), PK.seed || PK.root (32), M' at 0x3d0.
//
// Every tweakable hash is SHA-256(PK.seed || 0^48 || ADRSc || payload)
// truncated to 16 bytes (FIPS 205 §11.2.1, security category 1). ADRSc is
// kept as a number and written with one mstore at 0x36, over the last 10
// bytes of padding (always zero) and itself:
//   bits 168..175 layer, 104..167 tree, 96..103 type, 64..95 key pair,
//   32..63 chain or tree height, 0..31 hash or tree index.
//
// Gas depends only on the WOTS+ chain lengths: there is no early exit, and
// the left/right order on authentication paths is chosen without a branch.
// script/gen-test-copies.sh relies on that to measure VERIFY_GAS_BOUND.
//
// No hash call's success is checked. 0x02 fails only for want of gas, and a
// failed call uses all the gas it was forwarded, 63/64 of what was left,
// which was then under 210: the verifier is left with at most 1 gas and
// runs out at its next instruction. A failed hash can only end in the whole
// call reverting, never in acceptance.
object "SlhDsaSha2_128sVerifier" {
    code {
        datacopy(0, dataoffset("runtime"), datasize("runtime"))
        return(0, datasize("runtime"))
    }
    object "runtime" {
        code {
            if callvalue() { revert(0, 0) }
            switch shr(224, calldataload(0))
            // verify(bytes,bytes32,bytes)
            case 0x024ad318 {
                let kOff, kLen := bytesArg(4)
                let sOff, sLen := bytesArg(0x44)
                let result := shl(224, 0xffffffff)
                if and(eq(kLen, 32), eq(sLen, 7856)) {
                    // M' = 0x00 || 22 || "parallax-pq-account/v1" || hash
                    mstore(0x3d0, 0x0016706172616c6c61782d70712d6163636f756e742f76310000000000000000)
                    mstore(0x3e8, calldataload(0x24))
                    if slhVerify(calldataload(kOff), 56, sOff) { result := shl(224, 0x024ad318) }
                }
                mstore(0, result)
                return(0, 32)
            }
            // keyLength()
            case 0xf7de87ae {
                mstore(0, 32)
                return(0, 32)
            }
            // VERIFY_GAS_BOUND()
            case 0x9b0b11a2 {
                mstore(0, 1030000)
                return(0, 32)
            }
            // verifyInternal(bytes32,bytes,bytes)
            case 0xcc085617 {
                let mOff, mLen := bytesArg(0x24)
                let sOff, sLen := bytesArg(0x44)
                let ok := 0
                if and(eq(sLen, 7856), lt(mLen, 0x10000)) {
                    calldatacopy(0x3d0, mOff, mLen)
                    ok := slhVerify(calldataload(4), mLen, sOff)
                }
                mstore(0, ok)
                return(0, 32)
            }
            default { revert(0, 0) }

            // The `bytes` argument whose offset is at `head`: where its data
            // starts and its length, or a length of 2^256 - 1 if it isn't
            // encoded within the calldata (which no length check accepts).
            function bytesArg(head) -> off, len {
                let rel := calldataload(head)
                len := not(0)
                if lt(rel, 0x100000000) {
                    off := add(add(4, rel), 32)
                    let l := calldataload(sub(off, 32))
                    if and(lt(l, 0x100000000), iszero(gt(add(off, l), calldatasize()))) { len := l }
                }
            }

            // slh_verify_internal (FIPS 205 Algorithm 20) for a 7,856-byte
            // signature at calldata `s` and M' already at 0x3d0.
            function slhVerify(pk, mLen, s) -> ok {
                // ---- H_msg: MGF1-SHA-256(R || PK.seed || SHA-256(R ||
                // PK.seed || PK.root || M'), 30); for m = 30 the first
                // MGF1 block is enough.
                mstore(0x3a0, shl(128, shr(128, calldataload(s))))
                mstore(0x3b0, pk)
                pop(staticcall(gas(), 2, 0x3a0, add(48, mLen), 0x3c0, 32))
                mstore(0x3e0, 0)
                pop(staticcall(gas(), 2, 0x3a0, 68, 0x3a0, 32))
                let dg := mload(0x3a0)

                // ---- Steps 7-10: md (21 bytes), then 7 bytes of tree index
                // mod 2^54, then 2 bytes of leaf index mod 2^9.
                let md := shr(88, dg)
                let idxTree := and(shr(32, dg), 0x3fffffffffffff)
                let idxLeaf := and(shr(16, dg), 0x1ff)

                let seedWord := shl(128, shr(128, pk))
                mstore(0x000, seedWord)
                mstore(0x020, 0)
                mstore(0x100, seedWord)
                mstore(0x120, 0)

                // ---- fors_pkFromSig (Algorithm 17). FORS_TREE: type 3,
                // key pair idx_leaf, tree height, tree index.
                let fb := or(or(shl(104, idxTree), shl(96, 3)), shl(64, idxLeaf))
                let tp := 0x156
                for { let i := 0 } lt(i, 14) { i := add(i, 1) } {
                    let x := or(shl(12, i), and(shr(sub(156, mul(12, i)), md), 0xfff))
                    let off := add(s, add(16, mul(208, i)))
                    mstore(0x36, or(fb, x))
                    mstore(0x56, calldataload(off))
                    pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                    // Its 12 levels, unrolled: the node in the second half, then
                    // the auth node over the first half if x is odd, else the second.
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 16), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0x100000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 32), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0x200000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 48), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0x300000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 64), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0x400000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 80), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0x500000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 96), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0x600000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 112), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0x700000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 128), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0x800000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 144), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0x900000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 160), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0xa00000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 176), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0xb00000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(off, 192), 16)
                    x := shr(1, x)
                    mstore(0x36, or(fb, or(0xc00000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(tp, mload(0x56))
                    tp := add(tp, 16)
                }
                // T_k over the roots. FORS_ROOTS: type 4, key pair idx_leaf.
                mstore(0x136, or(or(shl(104, idxTree), shl(96, 4)), shl(64, idxLeaf)))
                pop(staticcall(gas(), 2, 0x100, 310, 0x56, 32))

                // ---- ht_verify (Algorithm 13): 7 layers of xmss_pkFromSig
                // (Algorithm 11), each signing the node below.
                let tree := idxTree
                let leaf := idxLeaf
                for { let layer := 0 } lt(layer, 7) { layer := add(layer, 1) } {
                    if layer {
                        leaf := and(tree, 0x1ff)
                        tree := shr(9, tree)
                    }
                    let lb := or(shl(168, layer), shl(104, tree))
                    let sp := add(s, add(2928, mul(704, layer)))

                    // wots_pkFromSig (Algorithm 8). The 32 message digits are
                    // the node's nibbles, high first; the checksum
                    // sum(15 - digit) < 4096 gives the last 3. All 35 as one
                    // number, the next digit always at bits 136..139.
                    let dd := wotsDigits(shr(128, mload(0x56)))
                    // WOTS_HASH: type 0, key pair leaf, chain, hash.
                    let cb := or(lb, shl(64, leaf))
                    tp := 0x156
                    for { let end := add(sp, 560) } lt(sp, end) {} {
                        {
                            mstore(0x56, calldataload(sp))
                            mstore(0x36, cb)
                            // chain (Algorithm 5): hash addresses digit to 14 in the last
                            // byte of ADRSc, 15 - digit steps run as blocks of 1, 2, 4 and 8.
                            let j := and(shr(136, dd), 15)
                            let n := sub(15, j)
                            if and(n, 1) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 1)
                            }
                            if and(n, 2) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 2)
                            }
                            if and(n, 4) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 2))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 3))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 4)
                            }
                            if and(n, 8) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 2))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 3))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 4))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 5))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 6))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 7))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                            }
                            mstore(tp, mload(0x56))
                            tp := add(tp, 16)
                            cb := add(cb, 0x100000000)
                            dd := shl(4, dd)
                            sp := add(sp, 16)
                        }
                        {
                            mstore(0x56, calldataload(sp))
                            mstore(0x36, cb)
                            // chain (Algorithm 5): hash addresses digit to 14 in the last
                            // byte of ADRSc, 15 - digit steps run as blocks of 1, 2, 4 and 8.
                            let j := and(shr(136, dd), 15)
                            let n := sub(15, j)
                            if and(n, 1) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 1)
                            }
                            if and(n, 2) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 2)
                            }
                            if and(n, 4) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 2))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 3))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 4)
                            }
                            if and(n, 8) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 2))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 3))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 4))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 5))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 6))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 7))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                            }
                            mstore(tp, mload(0x56))
                            tp := add(tp, 16)
                            cb := add(cb, 0x100000000)
                            dd := shl(4, dd)
                            sp := add(sp, 16)
                        }
                        {
                            mstore(0x56, calldataload(sp))
                            mstore(0x36, cb)
                            // chain (Algorithm 5): hash addresses digit to 14 in the last
                            // byte of ADRSc, 15 - digit steps run as blocks of 1, 2, 4 and 8.
                            let j := and(shr(136, dd), 15)
                            let n := sub(15, j)
                            if and(n, 1) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 1)
                            }
                            if and(n, 2) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 2)
                            }
                            if and(n, 4) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 2))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 3))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 4)
                            }
                            if and(n, 8) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 2))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 3))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 4))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 5))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 6))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 7))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                            }
                            mstore(tp, mload(0x56))
                            tp := add(tp, 16)
                            cb := add(cb, 0x100000000)
                            dd := shl(4, dd)
                            sp := add(sp, 16)
                        }
                        {
                            mstore(0x56, calldataload(sp))
                            mstore(0x36, cb)
                            // chain (Algorithm 5): hash addresses digit to 14 in the last
                            // byte of ADRSc, 15 - digit steps run as blocks of 1, 2, 4 and 8.
                            let j := and(shr(136, dd), 15)
                            let n := sub(15, j)
                            if and(n, 1) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 1)
                            }
                            if and(n, 2) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 2)
                            }
                            if and(n, 4) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 2))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 3))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 4)
                            }
                            if and(n, 8) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 2))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 3))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 4))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 5))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 6))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 7))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                            }
                            mstore(tp, mload(0x56))
                            tp := add(tp, 16)
                            cb := add(cb, 0x100000000)
                            dd := shl(4, dd)
                            sp := add(sp, 16)
                        }
                        {
                            mstore(0x56, calldataload(sp))
                            mstore(0x36, cb)
                            // chain (Algorithm 5): hash addresses digit to 14 in the last
                            // byte of ADRSc, 15 - digit steps run as blocks of 1, 2, 4 and 8.
                            let j := and(shr(136, dd), 15)
                            let n := sub(15, j)
                            if and(n, 1) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 1)
                            }
                            if and(n, 2) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 2)
                            }
                            if and(n, 4) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 2))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 3))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                j := add(j, 4)
                            }
                            if and(n, 8) {
                                mstore8(0x55, j)
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 1))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 2))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 3))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 4))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 5))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 6))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                                mstore8(0x55, add(j, 7))
                                pop(staticcall(gas(), 2, callvalue(), 102, 0x56, returndatasize()))
                            }
                            mstore(tp, mload(0x56))
                            tp := add(tp, 16)
                            cb := add(cb, 0x100000000)
                            dd := shl(4, dd)
                            sp := add(sp, 16)
                        }
                    }
                    // T_len over the chain ends. WOTS_PK: type 1, key pair leaf.
                    mstore(0x136, or(lb, or(shl(96, 1), shl(64, leaf))))
                    pop(staticcall(gas(), 2, 0x100, 646, 0x56, 32))

                    // The authentication path (sp is now at it). TREE: type
                    // 2, tree height, tree index.
                    let tb := or(lb, shl(96, 2))
                    let x := leaf
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), sp, 16)
                    x := shr(1, x)
                    mstore(0x36, or(tb, or(0x100000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(sp, 16), 16)
                    x := shr(1, x)
                    mstore(0x36, or(tb, or(0x200000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(sp, 32), 16)
                    x := shr(1, x)
                    mstore(0x36, or(tb, or(0x300000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(sp, 48), 16)
                    x := shr(1, x)
                    mstore(0x36, or(tb, or(0x400000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(sp, 64), 16)
                    x := shr(1, x)
                    mstore(0x36, or(tb, or(0x500000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(sp, 80), 16)
                    x := shr(1, x)
                    mstore(0x36, or(tb, or(0x600000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(sp, 96), 16)
                    x := shr(1, x)
                    mstore(0x36, or(tb, or(0x700000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(sp, 112), 16)
                    x := shr(1, x)
                    mstore(0x36, or(tb, or(0x800000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                    mstore(0x66, mload(0x56))
                    calldatacopy(sub(0x66, shl(4, and(x, 1))), add(sp, 128), 16)
                    x := shr(1, x)
                    mstore(0x36, or(tb, or(0x900000000, x)))
                    pop(staticcall(gas(), 2, callvalue(), 118, 0x56, returndatasize()))
                }

                // The top layer's root must be PK.root.
                ok := eq(shr(128, mload(0x56)), and(pk, 0xffffffffffffffffffffffffffffffff))
            }

            // The 35 WOTS+ digits of a 16-byte message m: its 32 nibbles,
            // then the 3 of the checksum sum(15 - nibble), summed without a
            // loop: nibble pairs into 16 byte lanes, those into 8 lanes of
            // 16 bits, and the 8 lanes into the top one by one multiplication.
            function wotsDigits(m) -> digits {
                let y := add(and(m, 0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f), and(shr(4, m), 0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f))
                y := add(and(y, 0x00ff00ff00ff00ff00ff00ff00ff00ff), and(shr(8, y), 0x00ff00ff00ff00ff00ff00ff00ff00ff))
                let csum := sub(480, and(shr(112, mul(y, 0x00010001000100010001000100010001)), 0xffff))
                digits := or(shl(12, m), csum)
            }
        }
    }
}
