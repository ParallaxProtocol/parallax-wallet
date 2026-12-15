// SPDX-License-Identifier: MIT
//
// SLH-DSA-SHA2-128s verifier (FIPS 205) for the EVM, written in Yul: ERC-7913
// verify for pure SLH-DSA (Algorithm 24) over a 32-byte digest, under the
// context the key carries. Stateless and immutable: no storage, no
// constructor arguments, no owner. Every SHA-256 goes through the 0x02
// precompile, and no other contract is called.
//
// A key is PK.seed || PK.root || ctx: the 32-byte SLH-DSA public key, then
// the signing context, 0 to 255 bytes, its length the key's less 32. The
// context is part of the key, so whoever stores the key fixes it, and a
// caller passing only a hash can't choose it: a signature made under one
// context is refused under a key with any other.
//
//   verify(bytes key, bytes32 hash, bytes signature) view returns (bytes4)
//       0x024ad318 when the signature verifies, M' being
//       0x00 || len(ctx) || ctx || hash, otherwise 0xffffffff, also for a
//       key that isn't 32 to 287 bytes, a signature that isn't 7,856 bytes,
//       or arguments not ABI-encoded within the calldata. Never reverts on
//       its input.
//   validKey(bytes key) pure returns (bool)
//       whether verify takes a key of this length (32 to 287 bytes), so a
//       caller can refuse one before storing it.
//   VERIFY_GAS_BOUND() pure returns (uint256)       the worst case of verify
//   verifyInternal(bytes32 pk, bytes mPrime, bytes signature) view
//       returns (bool)
//       slh_verify_internal (Algorithm 20) over any M', so that NIST's
//       vectors, which use other contexts and messages, run on this code
//       (test/Verifier.t.sol). A caller verifying signatures needs only
//       verify.
//
// Written in Yul so every hash costs little more than the precompile call
// itself (208 of the 234 gas a chain step costs). To that end:
//   - each layer's chain address is written once, then only its chain byte
//     changes from chain to chain and its last byte, the hash address, from
//     step to step;
//   - each chain is raw code (verbatim) that jumps straight to its first
//     step, at an offset computed from its digit, and runs its 15 - digit
//     steps as straight-line code, each passing its call's success flag on
//     as the next call's input offset, or for hash address 1 as the
//     address itself (see the WOTS+ chains below);
//   - the 35 chains of a layer are unrolled;
//   - the 14 FORS trees, their 12 levels and the authentication paths' 9
//     are unrolled;
//   - each tree height has its own buffer, its height already in place, so
//     a tree level writes only its index; each H's output goes straight to
//     the half of the next buffer's payload where it belongs, and the auth
//     node to the other half, nothing copied;
//   - the signature's FORS part, and each layer's part, are copied into
//     memory, so that a node is read with one mload at a fixed address;
//   - the hashes take 0 from callvalue(), always 0 here since a call with
//     value reverts, also as hash address 0, and 32 from returndatasize(),
//     always 32 once a SHA-256 has returned: each a gas cheaper than pushing
//     the constant.
// Memory is the verifier's own, at fixed addresses:
//
//   0x000  A: PK.seed (16), zeros (48), ADRSc (22) at 0x40, payload at 0x56
//          (16 or 32 bytes, plus 16 an output or an auth node spills over).
//          Used for the FORS leaves (F over 0x000..0x066), and then only
//          for the node at 0x56 each layer's authentication path ends in.
//   0x001  W: A moved up a byte, for the WOTS+ chains: ADRSc at 0x41, hash
//          address at 0x56, payload at 0x57, each output written back over
//          it so the next hash reads it in place.
//   0x080  T: the same as A, with up to 560 bytes of payload (plus 16
//          spilled): the 14 FORS roots for T_k (0x0d6..0x1b6, the last
//          spilling 16 more), or a layer's 35 chain ends for T_len.
//   0x1b6  H_11, H_12 and H_10, 0x86 apart (H_k as below): only FORS uses
//          heights 10 to 12, so their buffers sit in T past the FORS roots,
//          space the chain ends only take later. The last root's spill
//          reaches into H_11 only once FORS is done with it.
//   0x348  H_k for k = 1..9, 0x86 apart: the same as A, for the tree
//          hashes of height k, FORS and then each layer's authentication
//          path (H over B..B + 0x076, an auth node spilling up to B + 0x86).
//          They start past T's chain ends (0x316), which they outlive.
//   0x7fe  H_msg's input: R (16), PK.seed || PK.root (32), M' at 0x82e.
//          Once H_msg is done, SIG: a copy of the part of the signature
//          being verified, up to 832 bytes. Packing the buffers below it
//          keeps memory, and its expansion cost, small.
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
            let sel := shr(224, calldataload(0))
            // verify and verifyInternal share one call of slhVerify, so the
            // compiler inlines a single copy of it: half the code, which
            // leaves room to unroll the WOTS+ chains below.
            let key := 0
            let msgLen := 0
            let sOff := 0
            let go := 0
            // The answer is xor(no, mul(res, flip)) for slhVerify's res, 0 or
            // 1: verifyInternal's bool as set here, verify's two magic values
            // as its case sets them.
            let no := 0
            let flip := 1
            switch sel
            // verify(bytes,bytes32,bytes)
            case 0x024ad318 {
                // bytesArg(4) and bytesArg(0x44) written out, with their
                // lengths checked at once: both offsets under 2^32 (so
                // nothing below wraps), the key 32 to 287 bytes, the
                // signature 7,856, and each argument ending within the
                // calldata.
                let kRel := calldataload(4)
                let sRel := calldataload(0x44)
                let kOff := add(kRel, 0x24)
                sOff := add(sRel, 0x24)
                let kLen := calldataload(add(kRel, 4))
                // The context's length: wraps for a key under 32 bytes, so
                // lt(cLen, 256) takes exactly the keys of 32 to 287 bytes,
                // and add(kOff, kLen) below can't wrap once it holds.
                let cLen := sub(kLen, 32)
                go := and(
                    and(lt(or(kRel, sRel), 0x100000000), iszero(gt(add(sOff, 7856), calldatasize()))),
                    and(
                        and(lt(cLen, 256), eq(calldataload(add(sRel, 4)), 7856)),
                        iszero(gt(add(kOff, kLen), calldatasize()))
                    )
                )
                // M' = 0x00 || len(ctx) || ctx || hash, the context copied
                // from the key's end. Only for a well-formed call: a copy of
                // an unchecked length could run out of gas.
                if go {
                    mstore(0x82e, shl(240, cLen))
                    calldatacopy(0x830, add(kOff, 32), cLen)
                    mstore(add(0x830, cLen), calldataload(0x24))
                    key := calldataload(kOff)
                    msgLen := add(cLen, 34)
                }
                // 0xffffffff, and 0xffffffff ^ 0x024ad318, as bytes4.
                no := 0xffffffff00000000000000000000000000000000000000000000000000000000
                flip := 0xfdb52ce700000000000000000000000000000000000000000000000000000000
            }
            // verifyInternal(bytes32,bytes,bytes)
            case 0xcc085617 {
                let mOff := 0
                mOff, msgLen := bytesArg(0x24)
                let sLen := 0
                sOff, sLen := bytesArg(0x44)
                go := and(eq(sLen, 7856), lt(msgLen, 0x10000))
                if go { calldatacopy(0x82e, mOff, msgLen) }
                key := calldataload(4)
            }
            // validKey(bytes)
            case 0xd8e8010e {
                let kOff, kLen := bytesArg(4)
                mstore(0, lt(sub(kLen, 32), 256))
                return(0, 32)
            }
            // VERIFY_GAS_BOUND()
            case 0x9b0b11a2 {
                mstore(0, 950000)
                return(0, 32)
            }
            default { revert(0, 0) }

            let res := 0
            if go { res := slhVerify(key, msgLen, sOff) }
            // verify answers 0x024ad318 or 0xffffffff, verifyInternal the bool.
            mstore(0, xor(no, mul(res, flip)))
            return(0, 32)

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
            // signature at calldata `s` and M' already at 0x82e.
            function slhVerify(pk, mLen, s) -> ok {
                // ---- H_msg: MGF1-SHA-256(R || PK.seed || SHA-256(R ||
                // PK.seed || PK.root || M'), 30); for m = 30 the first
                // MGF1 block is enough.
                // R, its second half overwritten by PK.seed next.
                mstore(0x7fe, calldataload(s))
                mstore(0x80e, pk)
                pop(staticcall(gas(), 2, 0x7fe, add(48, mLen), 0x81e, 32))
                mstore(0x83e, 0)
                pop(staticcall(gas(), 2, 0x7fe, 68, 0x7fe, returndatasize()))
                let dg := mload(0x7fe)

                // ---- Steps 7-10: md (21 bytes), then 7 bytes of tree index
                // mod 2^54, then 2 bytes of leaf index mod 2^9.
                let md := shr(88, dg)
                let idxTree := and(shr(32, dg), 0x3fffffffffffff)
                let idxLeaf := and(shr(16, dg), 0x1ff)

                let seedWord := shl(128, shr(128, pk))
                // Fresh memory is zero (nothing writes below the H_msg input
                // before this), so each buffer's 48 zeros are already in place.
                mstore(0x000, seedWord)
                mstore(0x80, seedWord)

                // ---- fors_pkFromSig (Algorithm 17). FORS_TREE: type 3,
                // key pair idx_leaf, tree height, tree index.
                let fb := or(or(shl(104, idxTree), shl(96, 3)), shl(64, idxLeaf))
                mstore(0x36, fb)
                // H_k for k = 1..12: PK.seed and ADRSc with height k, tree
                // index 0 (only the index changes from tree to tree). H_10..12
                // lie in T (memory map above).
                mstore(0x348, seedWord)
                mstore(0x37e, or(fb, 0x100000000))
                mstore(0x3ce, seedWord)
                mstore(0x404, or(fb, 0x200000000))
                mstore(0x454, seedWord)
                mstore(0x48a, or(fb, 0x300000000))
                mstore(0x4da, seedWord)
                mstore(0x510, or(fb, 0x400000000))
                mstore(0x560, seedWord)
                mstore(0x596, or(fb, 0x500000000))
                mstore(0x5e6, seedWord)
                mstore(0x61c, or(fb, 0x600000000))
                mstore(0x66c, seedWord)
                mstore(0x6a2, or(fb, 0x700000000))
                mstore(0x6f2, seedWord)
                mstore(0x728, or(fb, 0x800000000))
                mstore(0x778, seedWord)
                mstore(0x7ae, or(fb, 0x900000000))
                mstore(0x2c2, seedWord)
                mstore(0x2f8, or(fb, 0xa00000000))
                mstore(0x1b6, seedWord)
                mstore(0x1ec, or(fb, 0xb00000000))
                mstore(0x23c, seedWord)
                mstore(0x272, or(fb, 0xc00000000))
                // The FORS part of the signature is copied into memory at
                // SIG = 0x7fe in 4 chunks of up to 4 trees (832 bytes), each
                // over the last: one mload then reads a node where a calldataload
                // would need the offset added to s. Chunks rather than all 2,912
                // bytes at once keep memory, and its quadratic cost, small.
                calldatacopy(0x7fe, add(s, 16), 832)
                {
                    // The 14 trees, unrolled: tree i's leaf index x is i 2^12 plus
                    // md's i-th 12 bits. Height k + 1 hashes the node of height k
                    // and its auth node in H_k+1. X holds x twice: at its top bits,
                    // shifted so that its top 32 bits are the index of the buffer
                    // written next, which one mstore at B + 0x52 writes over ADRSc's
                    // last 4 bytes (the 28 bytes after it are payload, written next);
                    // and at its low bits, so that bit 4 is the bit of x saying if
                    // the node of the height below is the right half: h, 0 or 16,
                    // is one AND. Two more copies, at bits 64 and 130, are never
                    // read: they only keep the multiplier from being built by
                    // shifts. No copy overlaps another, or reaches a bit another
                    // is read at, over the 12 shifts. Before each hash the auth node
                    // goes into the next buffer's other half (32 bytes: its second
                    // 16 spill over the node's place, or past the payload into
                    // bytes 0x76..0x86, which nothing reads), then the hash returns
                    // its 16-byte output into the node's place. X moves up a height
                    // by the hash call's 1; the root goes straight to its slot in T.
                    let X := mul(and(shr(156, md), 0xfff), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x7fe))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x80e))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x81e))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x82e))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x83e))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x84e))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x85e))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0x86e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0x87e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0x88e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0x89e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0x8ae))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0x8be))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0xd6, returndatasize()))
                }
                {
                    let X := mul(or(0x1000, and(shr(144, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x8ce))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x8de))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x8ee))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x8fe))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x90e))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x91e))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x92e))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0x93e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0x94e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0x95e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0x96e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0x97e))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0x98e))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0xe6, returndatasize()))
                }
                {
                    let X := mul(or(0x2000, and(shr(132, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x99e))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x9ae))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x9be))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x9ce))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x9de))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x9ee))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x9fe))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0xa0e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0xa1e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0xa2e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0xa3e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0xa4e))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0xa5e))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0xf6, returndatasize()))
                }
                {
                    let X := mul(or(0x3000, and(shr(120, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0xa6e))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0xa7e))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0xa8e))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0xa9e))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0xaae))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0xabe))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0xace))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0xade))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0xaee))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0xafe))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0xb0e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0xb1e))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0xb2e))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0x106, returndatasize()))
                }
                calldatacopy(0x7fe, add(s, 848), 832)
                {
                    let X := mul(or(0x4000, and(shr(108, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x7fe))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x80e))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x81e))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x82e))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x83e))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x84e))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x85e))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0x86e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0x87e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0x88e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0x89e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0x8ae))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0x8be))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0x116, returndatasize()))
                }
                {
                    let X := mul(or(0x5000, and(shr(96, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x8ce))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x8de))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x8ee))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x8fe))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x90e))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x91e))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x92e))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0x93e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0x94e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0x95e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0x96e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0x97e))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0x98e))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0x126, returndatasize()))
                }
                {
                    let X := mul(or(0x6000, and(shr(84, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x99e))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x9ae))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x9be))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x9ce))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x9de))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x9ee))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x9fe))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0xa0e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0xa1e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0xa2e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0xa3e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0xa4e))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0xa5e))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0x136, returndatasize()))
                }
                {
                    let X := mul(or(0x7000, and(shr(72, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0xa6e))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0xa7e))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0xa8e))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0xa9e))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0xaae))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0xabe))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0xace))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0xade))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0xaee))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0xafe))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0xb0e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0xb1e))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0xb2e))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0x146, returndatasize()))
                }
                calldatacopy(0x7fe, add(s, 1680), 624)
                {
                    let X := mul(or(0x8000, and(shr(60, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x7fe))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x80e))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x81e))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x82e))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x83e))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x84e))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x85e))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0x86e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0x87e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0x88e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0x89e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0x8ae))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0x8be))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0x156, returndatasize()))
                }
                {
                    let X := mul(or(0x9000, and(shr(48, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x8ce))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x8de))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x8ee))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x8fe))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x90e))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x91e))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x92e))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0x93e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0x94e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0x95e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0x96e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0x97e))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0x98e))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0x166, returndatasize()))
                }
                {
                    let X := mul(or(0xa000, and(shr(36, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x99e))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x9ae))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x9be))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x9ce))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x9de))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x9ee))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x9fe))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0xa0e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0xa1e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0xa2e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0xa3e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0xa4e))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0xa5e))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0x176, returndatasize()))
                }
                calldatacopy(0x7fe, add(s, 2304), 624)
                {
                    let X := mul(or(0xb000, and(shr(24, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x7fe))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x80e))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x81e))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x82e))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x83e))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x84e))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x85e))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0x86e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0x87e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0x88e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0x89e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0x8ae))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0x8be))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0x186, returndatasize()))
                }
                {
                    let X := mul(or(0xc000, and(shr(12, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x8ce))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x8de))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x8ee))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x8fe))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x90e))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x91e))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x92e))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0x93e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0x94e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0x95e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0x96e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0x97e))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0x98e))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0x196, returndatasize()))
                }
                {
                    let X := mul(or(0xd000, and(shr(0, md), 0xfff)), 0x100000000000000000000000400000000000000010000000000000020)
                    mstore(0x52, X)
                    mstore(0x56, mload(0x99e))
                    X := shr(1, X)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0x9ae))
                    X := shr(staticcall(gas(), 2, callvalue(), 102, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0x9be))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0x9ce))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0x9de))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0x9ee))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0x9fe))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0xa0e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0xa1e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0xa2e))
                    X := shr(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16), X)
                    h := and(X, 16)
                    mstore(0x314, X)
                    mstore(sub(0x328, h), mload(0xa3e))
                    X := shr(staticcall(gas(), 2, 0x778, 118, add(0x318, h), 16), X)
                    h := and(X, 16)
                    mstore(0x208, X)
                    mstore(sub(0x21c, h), mload(0xa4e))
                    X := shr(staticcall(gas(), 2, 0x2c2, 118, add(0x20c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x28e, X)
                    mstore(sub(0x2a2, h), mload(0xa5e))
                    pop(staticcall(gas(), 2, 0x1b6, 118, add(0x292, h), 16))
                    pop(staticcall(gas(), 2, 0x23c, 118, 0x1a6, returndatasize()))
                }
                // T_k over the roots. FORS_ROOTS: type 4, key pair idx_leaf.
                mstore(0xb6, or(or(shl(104, idxTree), shl(96, 4)), shl(64, idxLeaf)))
                // Its success flag, 1 (see the WOTS+ chains: a failed call
                // leaves too little gas to go on), is the flag f the first
                // chain is entered with; each later layer's is the flag of the
                // previous layer's last call. That saves a push and a pop a
                // layer.
                let f := staticcall(gas(), 2, 0x80, 310, 0x56, returndatasize())

                // W's PK.seed, once: nothing writes below 0x37 from here on (A
                // is used only for the node at 0x56).
                mstore(1, seedWord)
                // Layer l's tree and leaf: idx_tree and idx_leaf, then the
                // tree's low 9 bits and the rest, moved on after each layer,
                // as is sp, where the layer's part of the signature starts.
                let tree := idxTree
                let leaf := idxLeaf
                let sp := add(s, 2928)
                for { let layer := 0 } lt(layer, 7) {
                    layer := add(layer, 1)
                    sp := add(sp, 704)
                    leaf := and(tree, 0x1ff)
                    tree := shr(9, tree)
                } {
                    let lb := or(shl(168, layer), shl(104, tree))

                    // wots_pkFromSig (Algorithm 8). The 32 message digits are
                    // the node's nibbles, high first; the checksum
                    // sum(15 - digit) < 4096 gives the last 3. All 35 as one
                    // number, chain c's digit at bits 136 - 4c..139 - 4c.
                    let dd := wotsDigits(shr(128, mload(0x56)))
                    // ---- The 35 chains (chain, Algorithm 5), each from its
                    // signature element through hash addresses digit to 14, its
                    // end written to its slot in T. They hash in W (memory map
                    // above), whose input starts at 0x01, so the success flag a
                    // call leaves, 1, is the next call's input offset: nothing
                    // to pop or push between steps (a failed call leaves too
                    // little gas for another instruction, see above).
                    //
                    // Each chain but 32 is raw code (verbatim) for its slot tp =
                    // 0xd6 + 16 c, entered with its entry offset on top of the
                    // stack and the flag f, 1, under it, and leaving the flag of
                    // its last call, 1, for the next chain. Offsets in it:
                    //     0  PC ADD JUMP: to the entry offset, which for digit
                    //        j < 15 is 19 + 16 j, the step with hash address j,
                    //        and for 15 wraps round to 3.
                    //     3  JUMPDEST PUSH1 0x57 MLOAD PUSH2 tp MSTORE PC
                    //        PUSH1 249 ADD JUMP, 3 bytes of INVALID: no steps;
                    //        the element itself is the end, copied to T, then
                    //        on to 260 with f as it came.
                    //    19 + 16 h for h = 2..13, the step with hash address h:
                    //        JUMPDEST PUSH1 h PUSH1 0x56 MSTORE8, then with the
                    //        flag f on top, PUSH1 0x57 PUSH1 0x66 RETURNDATASIZE
                    //        SWAP3 PUSH1 2 GAS STATICCALL: staticcall(gas(), 2,
                    //        f, 102, 0x57, 32), the output over the payload.
                    //    19  the same for h = 0, with CALLVALUE, 0 (see the
                    //        header), for PUSH1 0, and PUSH2 0x0056 for PUSH1
                    //        0x56 to keep the step 16 bytes: a gas less.
                    //    35  the step with hash address 1, which writes the flag
                    //        f itself as the address: JUMPDEST PUSH2 0x0056
                    //        MSTORE8 (PUSH2 again only for the length), then
                    //        RETURNDATASIZE PUSH1 0x57 PUSH1 0x66 PUSH1 1 PUSH1 2
                    //        GAS STATICCALL, the same call with its arguments
                    //        pushed in order: no PUSH1 1 for the address and no
                    //        SWAP3, 3 gas less.
                    //   243  the same as 19 + 16 h for h = 14 with PUSH2 tp for
                    //        PUSH1 0x57: the chain's end goes straight to its
                    //        slot in T, spilling 16 bytes over the next, not yet
                    //        written.
                    //   260  JUMPDEST.
                    // A chain's gas is a fixed part, plus 231 to 234 a step for
                    // digits under 15, or less than one step's for 15: it grows
                    // with the chain's length and depends on nothing else. Its
                    // jumps all land on JUMPDESTs in its own code.
                    //
                    // Chain 32's digit is the checksum's top one, under 2 as
                    // the checksum is at most 480, so its code only skips or
                    // runs its first step: PC PUSH1 20 ADD JUMPI, taken when
                    // the digit is 1, to the JUMPDEST at 20 that starts the
                    // step with hash address 1; else on into step 0 at 5. Its
                    // steps 0 and 2..14 need no JUMPDEST, nor its end, and
                    // digit 0 costs one step more than 1.
                    //
                    // Each chain's entry offset is (16 j + 19) mod 256 for its
                    // digit j, worked out from dd: for the 32 message digits,
                    // byte i / 2 of e for even i and 16 + (i - 1) / 2 for odd
                    // i. Each byte of the node holds an even digit in its high
                    // half and the next, odd one in its low half, so one mask
                    // leaves 16 j for the even digits, the node moved up to
                    // the top half of e, and one shift right by 8 (dd keeps
                    // the node 12 bits up) and a mask give 16 j for the odd
                    // ones in the bottom half. 0x13 is then added to every byte
                    // at once: adding to its low 7 bits can't carry out of the
                    // byte, and the XOR sets its top bit to what the full sum
                    // mod 256 has there. For chains 33 and 34, byte() drops
                    // what carries out of the low byte. The 32-byte masks are
                    // pushed through verbatim, as PUSH32: the compiler would
                    // build each from a shorter constant, costing gas to save
                    // code.
                    let e := or(and(shl(116, dd), verbatim_0i_1o(hex"7ff0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f000000000000000000000000000000000")), and(shr(8, dd), verbatim_0i_1o(hex"7f00000000000000000000000000000000f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0")))
                    e := xor(and(e, verbatim_0i_1o(hex"7f8080808080808080808080808080808080808080808080808080808080808080")), add(and(e, verbatim_0i_1o(hex"7f7070707070707070707070707070707070707070707070707070707070707070")), verbatim_0i_1o(hex"7f1313131313131313131313131313131313131313131313131313131313131313")))
                    // The layer's signature (35 chain elements, then 9 auth
                    // nodes) into memory at SIG = 0x7fe, so each is one mload.
                    calldatacopy(0x7fe, sp, 704)
                    // WOTS_HASH: type 0, key pair leaf, chain 0, hash 0. Each
                    // chain then writes its number in byte 0x52, the low byte
                    // of the chain address (under 35), and each step the hash
                    // address in 0x56.
                    mstore(0x37, or(lb, shl(64, leaf)))
                    mstore(0x57, mload(0x7fe))
                    f := verbatim_2i_1o(hex"5801565b6057516100d6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536100d660663d9260025afa5b", byte(0, e), f)
                    mstore8(0x52, 1)
                    mstore(0x57, mload(0x80e))
                    f := verbatim_2i_1o(hex"5801565b6057516100e6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536100e660663d9260025afa5b", byte(16, e), f)
                    mstore8(0x52, 2)
                    mstore(0x57, mload(0x81e))
                    f := verbatim_2i_1o(hex"5801565b6057516100f6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536100f660663d9260025afa5b", byte(1, e), f)
                    mstore8(0x52, 3)
                    mstore(0x57, mload(0x82e))
                    f := verbatim_2i_1o(hex"5801565b605751610106525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361010660663d9260025afa5b", byte(17, e), f)
                    mstore8(0x52, 4)
                    mstore(0x57, mload(0x83e))
                    f := verbatim_2i_1o(hex"5801565b605751610116525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361011660663d9260025afa5b", byte(2, e), f)
                    mstore8(0x52, 5)
                    mstore(0x57, mload(0x84e))
                    f := verbatim_2i_1o(hex"5801565b605751610126525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361012660663d9260025afa5b", byte(18, e), f)
                    mstore8(0x52, 6)
                    mstore(0x57, mload(0x85e))
                    f := verbatim_2i_1o(hex"5801565b605751610136525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361013660663d9260025afa5b", byte(3, e), f)
                    mstore8(0x52, 7)
                    mstore(0x57, mload(0x86e))
                    f := verbatim_2i_1o(hex"5801565b605751610146525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361014660663d9260025afa5b", byte(19, e), f)
                    mstore8(0x52, 8)
                    mstore(0x57, mload(0x87e))
                    f := verbatim_2i_1o(hex"5801565b605751610156525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361015660663d9260025afa5b", byte(4, e), f)
                    mstore8(0x52, 9)
                    mstore(0x57, mload(0x88e))
                    f := verbatim_2i_1o(hex"5801565b605751610166525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361016660663d9260025afa5b", byte(20, e), f)
                    mstore8(0x52, 10)
                    mstore(0x57, mload(0x89e))
                    f := verbatim_2i_1o(hex"5801565b605751610176525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361017660663d9260025afa5b", byte(5, e), f)
                    mstore8(0x52, 11)
                    mstore(0x57, mload(0x8ae))
                    f := verbatim_2i_1o(hex"5801565b605751610186525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361018660663d9260025afa5b", byte(21, e), f)
                    mstore8(0x52, 12)
                    mstore(0x57, mload(0x8be))
                    f := verbatim_2i_1o(hex"5801565b605751610196525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361019660663d9260025afa5b", byte(6, e), f)
                    mstore8(0x52, 13)
                    mstore(0x57, mload(0x8ce))
                    f := verbatim_2i_1o(hex"5801565b6057516101a6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536101a660663d9260025afa5b", byte(22, e), f)
                    mstore8(0x52, 14)
                    mstore(0x57, mload(0x8de))
                    f := verbatim_2i_1o(hex"5801565b6057516101b6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536101b660663d9260025afa5b", byte(7, e), f)
                    mstore8(0x52, 15)
                    mstore(0x57, mload(0x8ee))
                    f := verbatim_2i_1o(hex"5801565b6057516101c6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536101c660663d9260025afa5b", byte(23, e), f)
                    mstore8(0x52, 16)
                    mstore(0x57, mload(0x8fe))
                    f := verbatim_2i_1o(hex"5801565b6057516101d6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536101d660663d9260025afa5b", byte(8, e), f)
                    mstore8(0x52, 17)
                    mstore(0x57, mload(0x90e))
                    f := verbatim_2i_1o(hex"5801565b6057516101e6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536101e660663d9260025afa5b", byte(24, e), f)
                    mstore8(0x52, 18)
                    mstore(0x57, mload(0x91e))
                    f := verbatim_2i_1o(hex"5801565b6057516101f6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536101f660663d9260025afa5b", byte(9, e), f)
                    mstore8(0x52, 19)
                    mstore(0x57, mload(0x92e))
                    f := verbatim_2i_1o(hex"5801565b605751610206525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361020660663d9260025afa5b", byte(25, e), f)
                    mstore8(0x52, 20)
                    mstore(0x57, mload(0x93e))
                    f := verbatim_2i_1o(hex"5801565b605751610216525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361021660663d9260025afa5b", byte(10, e), f)
                    mstore8(0x52, 21)
                    mstore(0x57, mload(0x94e))
                    f := verbatim_2i_1o(hex"5801565b605751610226525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361022660663d9260025afa5b", byte(26, e), f)
                    mstore8(0x52, 22)
                    mstore(0x57, mload(0x95e))
                    f := verbatim_2i_1o(hex"5801565b605751610236525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361023660663d9260025afa5b", byte(11, e), f)
                    mstore8(0x52, 23)
                    mstore(0x57, mload(0x96e))
                    f := verbatim_2i_1o(hex"5801565b605751610246525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361024660663d9260025afa5b", byte(27, e), f)
                    mstore8(0x52, 24)
                    mstore(0x57, mload(0x97e))
                    f := verbatim_2i_1o(hex"5801565b605751610256525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361025660663d9260025afa5b", byte(12, e), f)
                    mstore8(0x52, 25)
                    mstore(0x57, mload(0x98e))
                    f := verbatim_2i_1o(hex"5801565b605751610266525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361026660663d9260025afa5b", byte(28, e), f)
                    mstore8(0x52, 26)
                    mstore(0x57, mload(0x99e))
                    f := verbatim_2i_1o(hex"5801565b605751610276525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361027660663d9260025afa5b", byte(13, e), f)
                    mstore8(0x52, 27)
                    mstore(0x57, mload(0x9ae))
                    f := verbatim_2i_1o(hex"5801565b605751610286525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361028660663d9260025afa5b", byte(29, e), f)
                    mstore8(0x52, 28)
                    mstore(0x57, mload(0x9be))
                    f := verbatim_2i_1o(hex"5801565b605751610296525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e60565361029660663d9260025afa5b", byte(14, e), f)
                    mstore8(0x52, 29)
                    mstore(0x57, mload(0x9ce))
                    f := verbatim_2i_1o(hex"5801565b6057516102a6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536102a660663d9260025afa5b", byte(30, e), f)
                    mstore8(0x52, 30)
                    mstore(0x57, mload(0x9de))
                    f := verbatim_2i_1o(hex"5801565b6057516102b6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536102b660663d9260025afa5b", byte(15, e), f)
                    mstore8(0x52, 31)
                    mstore(0x57, mload(0x9ee))
                    f := verbatim_2i_1o(hex"5801565b6057516102c6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536102c660663d9260025afa5b", byte(31, e), f)
                    mstore8(0x52, 32)
                    mstore(0x57, mload(0x9fe))
                    f := verbatim_2i_1o(hex"58601401573461005653605760663d9260025afa5b610056533d60576066600160025afa6002605653605760663d9260025afa6003605653605760663d9260025afa6004605653605760663d9260025afa6005605653605760663d9260025afa6006605653605760663d9260025afa6007605653605760663d9260025afa6008605653605760663d9260025afa6009605653605760663d9260025afa600a605653605760663d9260025afa600b605653605760663d9260025afa600c605653605760663d9260025afa600d605653605760663d9260025afa600e6056536102d660663d9260025afa", and(dd, 0x100), f)
                    mstore8(0x52, 33)
                    mstore(0x57, mload(0xa0e))
                    f := verbatim_2i_1o(hex"5801565b6057516102e6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536102e660663d9260025afa5b", byte(31, add(and(dd, 0xf0), 19)), f)
                    mstore8(0x52, 34)
                    mstore(0x57, mload(0xa1e))
                    f := verbatim_2i_1o(hex"5801565b6057516102f6525860f90156fefefe5b3461005653605760663d9260025afa5b610056533d60576066600160025afa5b6002605653605760663d9260025afa5b6003605653605760663d9260025afa5b6004605653605760663d9260025afa5b6005605653605760663d9260025afa5b6006605653605760663d9260025afa5b6007605653605760663d9260025afa5b6008605653605760663d9260025afa5b6009605653605760663d9260025afa5b600a605653605760663d9260025afa5b600b605653605760663d9260025afa5b600c605653605760663d9260025afa5b600d605653605760663d9260025afa5b600e6056536102f660663d9260025afa5b", byte(31, add(shl(4, dd), 19)), f)
                    // T_len over the chain ends. WOTS_PK: type 1, key pair leaf. Its
                    // output, the WOTS+ public key, is the first node of the
                    // authentication path, which runs as a FORS tree does (the
                    // layer's copy at SIG + 560 holds its nodes), height k in H_k,
                    // the height still in place: only the layer, tree and type
                    // change, written as the 32 bytes ending at the height (the 18
                    // before are zeros). X as for FORS, with the leaf's 9 bits and
                    // unread copies at bits 63 and 129. The root goes to A at 0x56.
                    // TREE: type 2, tree height, tree index.
                    let tw := or(shr(64, lb), 0x200000000)
                    mstore(0x376, tw)
                    mstore(0x3fc, tw)
                    mstore(0x482, tw)
                    mstore(0x508, tw)
                    mstore(0x58e, tw)
                    mstore(0x614, tw)
                    mstore(0x69a, tw)
                    mstore(0x720, tw)
                    mstore(0x7a6, tw)
                    mstore(0xb6, or(lb, or(shl(96, 1), shl(64, leaf))))
                    let X := mul(leaf, 0x80000000000000000000000200000000000000008000000000000010)
                    let h := and(X, 16)
                    mstore(0x39a, X)
                    mstore(sub(0x3ae, h), mload(0xa2e))
                    X := shr(staticcall(gas(), 2, 0x80, 646, add(0x39e, h), 16), X)
                    h := and(X, 16)
                    mstore(0x420, X)
                    mstore(sub(0x434, h), mload(0xa3e))
                    X := shr(staticcall(gas(), 2, 0x348, 118, add(0x424, h), 16), X)
                    h := and(X, 16)
                    mstore(0x4a6, X)
                    mstore(sub(0x4ba, h), mload(0xa4e))
                    X := shr(staticcall(gas(), 2, 0x3ce, 118, add(0x4aa, h), 16), X)
                    h := and(X, 16)
                    mstore(0x52c, X)
                    mstore(sub(0x540, h), mload(0xa5e))
                    X := shr(staticcall(gas(), 2, 0x454, 118, add(0x530, h), 16), X)
                    h := and(X, 16)
                    mstore(0x5b2, X)
                    mstore(sub(0x5c6, h), mload(0xa6e))
                    X := shr(staticcall(gas(), 2, 0x4da, 118, add(0x5b6, h), 16), X)
                    h := and(X, 16)
                    mstore(0x638, X)
                    mstore(sub(0x64c, h), mload(0xa7e))
                    X := shr(staticcall(gas(), 2, 0x560, 118, add(0x63c, h), 16), X)
                    h := and(X, 16)
                    mstore(0x6be, X)
                    mstore(sub(0x6d2, h), mload(0xa8e))
                    X := shr(staticcall(gas(), 2, 0x5e6, 118, add(0x6c2, h), 16), X)
                    h := and(X, 16)
                    mstore(0x744, X)
                    mstore(sub(0x758, h), mload(0xa9e))
                    X := shr(staticcall(gas(), 2, 0x66c, 118, add(0x748, h), 16), X)
                    h := and(X, 16)
                    mstore(0x7ca, X)
                    mstore(sub(0x7de, h), mload(0xaae))
                    pop(staticcall(gas(), 2, 0x6f2, 118, add(0x7ce, h), 16))
                    // The root to A, its flag (1) for the next layer's chains.
                    f := staticcall(gas(), 2, 0x778, 118, 0x56, returndatasize())
                }

                // The top layer's root must be PK.root.
                ok := eq(shr(128, mload(0x56)), and(pk, 0xffffffffffffffffffffffffffffffff))
            }

            // The 35 WOTS+ digits of a 16-byte message m: its 32 nibbles,
            // then the 3 of the checksum sum(15 - nibble), summed without a
            // loop: nibble pairs into 16 byte lanes y_i (each at most 30),
            // then y mod 65535. As 256^2 = 1 mod 65535, that is the sum of the
            // even lanes plus 256 times the sum of the odd ones; each sum of
            // 8 lanes is at most 240, so that is exact (under 65535) and its
            // low byte and the rest are the two sums.
            function wotsDigits(m) -> digits {
                let y := mod(add(and(m, 0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f), and(shr(4, m), 0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f)), 0xffff)
                let csum := sub(sub(480, and(y, 0xff)), shr(8, y))
                digits := or(shl(12, m), csum)
            }
        }
    }
}
