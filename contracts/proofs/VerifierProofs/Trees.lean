import Std.Tactic.BVDecide
import VerifierProofs.Memory

/-!
# FORS trees and authentication paths

src/SlhDsaSha2_128sVerifier.yul walks a FORS tree (Algorithm 17) or a
layer's authentication path (Algorithm 11) with one number X: the leaf's
index x multiplied by a constant that places copies of it

  - at the top, so that the top 32 bits of X are the tree index of the
    level written next, written by one `mstore(B + 0x52, X)` over the last 4
    bytes of that level's buffer's ADRSc (the tree index field);
  - at the bottom, so that bit 4 of X is the bit of x that says whether the
    node of the level below is the right half: h = and(X, 16) is 0 or 16;

and moves X up a level by shifting it right by the hash call's success
flag, 1. Two more copies only keep the constant from being built by shifts.

Then, before each H, the level's buffer gets X, the authentication node at
`sub(B + 0x66, h)`, and the hash of the level below at `add(B + 0x56, h)`.
These theorems show that gives FIPS 205's tree index and node order at
every level, for every leaf.
-/
namespace Verifier

/-- The FORS multiplier: `mul(x, K)` for tree index x = i · 2^12 + idx. -/
def K : BitVec 256 := 0x100000000000000000000000400000000000000010000000000000020

/-- The authentication paths' multiplier: `mul(leaf, KA)`. -/
def KA : BitVec 256 := 0x80000000000000000000000200000000000000008000000000000010

/-- FORS tree i's leaf index: `or(shl(12, i), and(shr(156 - 12 i, md), 0xfff))`
is i · 2^12 + idx for i < 14, idx < 2^12. -/
theorem fors_leaf_index (i : BitVec 4) (idx : BitVec 12) :
    (i.setWidth 256 <<< 12) ||| idx.setWidth 256 = i.setWidth 256 * 4096 + idx.setWidth 256 := by
  bv_decide

/-- At the leaf, `mstore(0x52, X)` writes the leaf's index x itself: the top
32 bits of x · K are x, for every x < 2^16 (14 trees of 2^12 leaves). -/
theorem fors_leaf_X (x : BitVec 16) :
    (x.setWidth 256 * K) >>> 224 = x.setWidth 256 := by
  simp only [K]
  bv_decide

/-- At height k = 1..12, after k shifts (`shr(1, X)`, then the hash
calls'), X's top 32 bits are the tree index x / 2^k (Algorithm 17, the index
stepped up as `index_step` shows), and `and(X, 16)` is 16 times bit k − 1 of
x: whether the node of height k − 1 is the right half (lines 9-13). -/
theorem fors_level_X (x : BitVec 16) (k : BitVec 8) (hk1 : 1 ≤ k) (hk : k ≤ 12) :
    let X := (x.setWidth 256 * K) >>> k.setWidth 256
    X >>> 224 = x.setWidth 256 >>> k.setWidth 256 ∧
      X &&& 16 = ((x.setWidth 256 >>> (k.setWidth 256 - 1)) &&& 1) <<< 4 := by
  simp only [K]
  bv_decide

/-- On an authentication path X starts at height 1, `mul(leaf, KA)`, and
after k − 1 shifts, at height k = 1..9, its top 32 bits are leaf / 2^k and
`and(X, 16)` is 16 times bit k − 1 of the leaf (Algorithm 11, lines 4-10). -/
theorem auth_level_X (leaf : BitVec 9) (k : BitVec 8) (hk1 : 1 ≤ k) (hk : k ≤ 9) :
    let X := (leaf.setWidth 256 * KA) >>> (k.setWidth 256 - 1)
    X >>> 224 = leaf.setWidth 256 >>> k.setWidth 256 ∧
      X &&& 16 = ((leaf.setWidth 256 >>> (k.setWidth 256 - 1)) &&& 1) <<< 4 := by
  simp only [KA]
  bv_decide

/-!
## A level's buffer

The window is B + 0x52 .. B + 0x86, 52 bytes: the tree index field
(4 bytes), the 32-byte payload H hashes, and 16 bytes an authentication
node's 32-byte write spills over. A level does

    mstore(B + 0x52, X)
    mstore(sub(B + 0x66, h), auth)            -- auth: the node's 32-byte mload
    staticcall(..., add(B + 0x56, h), 16)     -- the level below's hash, 16 bytes

with h = 16 if the node below is the right half and 0 if not.
-/

theorem level_buffer (mem : BitVec 416) (X auth : BitVec 256) (below : BitVec 128) (right : Bool) :
    let h := if right then 16 else 0
    let m1 := write 52 mem 0 32 X
    let m2 := write 52 m1 (20 - h) 32 auth
    let m3 := write 52 m2 (4 + h) 16 below
    let a := auth.extractLsb' 128 128
    read 52 m3 0 4 = X.extractLsb' 224 32 ∧
      read 52 m3 4 32 = (if right then a ++ below else below ++ a) := by
  cases right <;> simp only [read, write, Bool.false_eq_true, ↓reduceIte, Nat.reduceMul,
    Nat.reduceSub, Nat.reduceAdd] <;> bv_decide

/-- A FORS leaf: `mstore(0x52, X)` then `mstore(0x56, sk)` into A, which F
hashes through 0x66: the index field is X's top 4 bytes, the payload the
secret value, the first 16 bytes of the 32 loaded. -/
-- (A window holds every write whole: `write` doesn't clip.)
theorem leaf_buffer (mem : BitVec 416) (X sk : BitVec 256) :
    let m := write 52 (write 52 mem 0 32 X) 4 32 sk
    read 52 m 0 4 = X.extractLsb' 224 32 ∧ read 52 m 4 16 = sk.extractLsb' 128 128 := by
  simp only [read, write, Nat.reduceMul, Nat.reduceSub]
  bv_decide

end Verifier
