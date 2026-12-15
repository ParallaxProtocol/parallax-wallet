import Std.Tactic.BVDecide
import VerifierProofs.Fips205

/-!
# Compressed addresses

src/SlhDsaSha2_128sVerifier.yul keeps ADRSc as a number and writes it with
`mstore(0x36, word)`: the word's top 10 bytes land on the last 10 bytes of
PK.seed's zero padding, its low 22 bytes are ADRSc. Each theorem shows a
word the verifier builds is FIPS 205's ADRSc (§11.2) of the ADRS that the
standard's algorithm sets at that point (§4.2, Algorithms 8, 11, 13, 17),
with nothing above bit 175, so the padding stays zero. The fields' ranges
are those the verifier's values have: layer < 8, tree < 2^54, leaf < 2^9,
FORS tree index < 14·2^12, chain < 64, hash address < 16, height < 16.
-/
namespace Verifier
open Fips205

set_option maxRecDepth 100000

/-- Unfolds adrs/adrsc into one formula. -/
macro "unfold_adrs" : tactic =>
  `(tactic| simp only [adrsc, adrs, toInt, byte, WOTS_HASH, WOTS_PK, TREE, FORS_TREE, FORS_ROOTS,
      List.range, List.range.loop, List.foldl, Nat.reduceAdd, Nat.reduceSub, Nat.reduceMul])

/-- The layer and tree part every address of a hypertree layer shares:
`lb := or(shl(168, layer), shl(104, tree))`. -/
def lb (layer tree : BitVec 256) : BitVec 256 := (layer <<< 168) ||| (tree <<< 104)

/-- FORS_TREE (Algorithm 17): `fb := or(or(shl(104, idxTree), shl(96, 3)),
shl(64, idxLeaf))`, then `or(fb, or(shl(32, height), index))`, layer 0. -/
theorem fors_tree_adrsc (tree : BitVec 54) (leaf : BitVec 9) (height : BitVec 4) (index : BitVec 16) :
    let fb := ((tree.setWidth 256) <<< 104) ||| ((3 : BitVec 256) <<< 96) ||| (leaf.setWidth 256 <<< 64)
    let w := fb ||| ((height.setWidth 256 <<< 32) ||| index.setWidth 256)
    w = adrsc (adrs 0 (tree.setWidth 256) FORS_TREE (leaf.setWidth 256) (height.setWidth 256)
                (index.setWidth 256)) ∧ w >>> 176 = 0 := by
  unfold_adrs
  bv_decide

/-- FORS_ROOTS (Algorithm 17, lines 18-20): type 4, key pair idx_leaf. -/
theorem fors_roots_adrsc (tree : BitVec 54) (leaf : BitVec 9) :
    let w := ((tree.setWidth 256) <<< 104) ||| ((4 : BitVec 256) <<< 96) ||| (leaf.setWidth 256 <<< 64)
    w = adrsc (adrs 0 (tree.setWidth 256) FORS_ROOTS (leaf.setWidth 256) 0 0) ∧ w >>> 176 = 0 := by
  unfold_adrs
  bv_decide

/-- WOTS_HASH (Algorithms 5, 8): the chain's address `cb`, built as
`or(lb, shl(64, leaf))` plus 2^32 per chain before it, written with
`mstore(0x36, cb)`, then each step's `mstore8(0x55, j)`, which replaces the
word's last byte. -/
theorem wots_hash_adrsc (layer : BitVec 3) (tree : BitVec 54) (leaf : BitVec 9) (chain : BitVec 6)
    (j : BitVec 4) :
    let cb := (lb (layer.setWidth 256) (tree.setWidth 256) ||| (leaf.setWidth 256 <<< 64)) +
      (chain.setWidth 256 <<< 32)
    let w := (cb &&& ~~~0xff) ||| j.setWidth 256
    w = adrsc (adrs (layer.setWidth 256) (tree.setWidth 256) WOTS_HASH (leaf.setWidth 256)
                (chain.setWidth 256) (j.setWidth 256)) ∧ w >>> 176 = 0 := by
  simp only [lb]
  unfold_adrs
  bv_decide

/-- WOTS_PK (Algorithm 8, lines 13-15): type 1, key pair leaf. -/
theorem wots_pk_adrsc (layer : BitVec 3) (tree : BitVec 54) (leaf : BitVec 9) :
    let w := lb (layer.setWidth 256) (tree.setWidth 256) ||| (((1 : BitVec 256) <<< 96) ||| (leaf.setWidth 256 <<< 64))
    w = adrsc (adrs (layer.setWidth 256) (tree.setWidth 256) WOTS_PK (leaf.setWidth 256) 0 0) ∧
      w >>> 176 = 0 := by
  simp only [lb]
  unfold_adrs
  bv_decide

/-- TREE (Algorithm 11): `tb := or(lb, shl(96, 2))`, then
`or(tb, or(shl(32, height), index))`. -/
theorem tree_adrsc (layer : BitVec 3) (tree : BitVec 54) (height : BitVec 4) (index : BitVec 9) :
    let w := (lb (layer.setWidth 256) (tree.setWidth 256) ||| ((2 : BitVec 256) <<< 96)) |||
      ((height.setWidth 256 <<< 32) ||| index.setWidth 256)
    w = adrsc (adrs (layer.setWidth 256) (tree.setWidth 256) TREE 0 (height.setWidth 256)
                (index.setWidth 256)) ∧ w >>> 176 = 0 := by
  simp only [lb]
  unfold_adrs
  bv_decide

/-- Algorithms 11 and 17 step a tree index up a level as i/2 if it is even
and (i − 1)/2 if it is odd; the verifier shifts it right by one,
`x := shr(1, x)`. The same, for every index. -/
theorem index_step (i : BitVec 256) :
    (if i % 2 = 0 then i / 2 else (i - 1) / 2) = i >>> 1 := by
  bv_decide

end Verifier
