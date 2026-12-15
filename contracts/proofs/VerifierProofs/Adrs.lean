import Std.Tactic.BVDecide
import VerifierProofs.Fips205
import VerifierProofs.Memory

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

/-- WOTS_HASH (Algorithms 5, 8), in buffer W (its ADRSc at 0x41): each
layer writes `mstore(0x37, or(lb, shl(64, leaf)))`, chain 0 and hash 0;
each chain writes its number with `mstore8(0x52, c)`, the low byte of the
chain address, and each step its hash address with `mstore8(0x56, j)`. The
window is 0x37..0x57: W's last 10 bytes of padding, then ADRSc. -/
theorem wots_hash_adrsc (mem : BitVec 256) (layer : BitVec 3) (tree : BitVec 54) (leaf : BitVec 9)
    (chain : BitVec 6) (j : BitVec 4) :
    let w := lb (layer.setWidth 256) (tree.setWidth 256) ||| (leaf.setWidth 256 <<< 64)
    let m := write 32 (write 32 (write 32 mem 0 32 w) 27 1 (chain.setWidth 8)) 31 1 (j.setWidth 8)
    read 32 m 0 10 = 0 ∧
      (read 32 m 10 22).setWidth 256 = adrsc (adrs (layer.setWidth 256) (tree.setWidth 256) WOTS_HASH
        (leaf.setWidth 256) (chain.setWidth 256) (j.setWidth 256)) := by
  simp only [lb, read, write, Nat.reduceMul, Nat.reduceSub]
  unfold_adrs
  bv_decide

/-- W's padding: W is A moved up a byte, so its 48 zero bytes (0x11..0x41)
overlap A. Of what is written below 0x52 before the chains, A's PK.seed
(`mstore(0, seedWord)`), A's first ADRSc (`mstore(0x36, fb)`, layer 0) and
W's PK.seed (`mstore(1, seedWord)`), none puts anything but zeros there, on
memory that starts zero. The window is 0x00..0x57. -/
theorem w_padding (seed : BitVec 128) (tree : BitVec 54) (leaf : BitVec 9) :
    let seedWord := seed.setWidth 256 <<< 128
    let fb := ((tree.setWidth 256) <<< 104) ||| ((3 : BitVec 256) <<< 96) ||| (leaf.setWidth 256 <<< 64)
    let m := write 87 (write 87 (write 87 0 0 32 seedWord) 0x36 32 fb) 1 32 seedWord
    read 87 m 1 16 = seed ∧ read 87 m 0x11 48 = 0 := by
  simp only [read, write, Nat.reduceMul, Nat.reduceSub]
  bv_decide

/-!
## The buffers of each tree height

Buffer H_k (and A, for a FORS leaf, as height 0) gets its ADRSc for FORS
once, `mstore(B + 0x36, or(fb, shl(32, k)))`: layer 0, FORS_TREE, key pair
idx_leaf, height k, tree index 0. Each level then writes `mstore(B + 0x52,
X)`, whose top 4 bytes are the tree index (Trees.lean). An authentication
path reuses H_1..H_9: each layer writes `tw := or(shr(64, lb), 0x200000000)`
as the 32 bytes ending at the height field (`mstore(B + 0x2e, tw)`), which
sets layer, tree, type TREE and key pair 0 and leaves the height in place.
The window is B + 0x2e..B + 0x72: 8 bytes before the padding's last 10, the
padding's last 10 at 8..18, ADRSc at 18..40, and the rest of X's write.
-/

theorem fors_buffer_adrsc (mem : BitVec 544) (tree : BitVec 54) (leaf : BitVec 9) (height : BitVec 4)
    (X : BitVec 256) :
    let fb := ((tree.setWidth 256) <<< 104) ||| ((3 : BitVec 256) <<< 96) ||| (leaf.setWidth 256 <<< 64)
    let m := write 68 (write 68 mem 8 32 (fb ||| (height.setWidth 256 <<< 32))) 36 32 X
    read 68 m 8 10 = 0 ∧
      (read 68 m 18 22).setWidth 256 = adrsc (adrs 0 (tree.setWidth 256) FORS_TREE (leaf.setWidth 256)
        (height.setWidth 256) (X >>> 224)) := by
  simp only [read, write, Nat.reduceMul, Nat.reduceSub]
  unfold_adrs
  bv_decide

theorem auth_buffer_adrsc (mem : BitVec 544) (layer : BitVec 3) (tree ftree : BitVec 54)
    (fleaf : BitVec 9) (height : BitVec 4) (X : BitVec 256) :
    let fb := ((ftree.setWidth 256) <<< 104) ||| ((3 : BitVec 256) <<< 96) ||| (fleaf.setWidth 256 <<< 64)
    let tw := (lb (layer.setWidth 256) (tree.setWidth 256) >>> 64) ||| 0x200000000
    let m := write 68 (write 68 (write 68 mem 8 32 (fb ||| (height.setWidth 256 <<< 32))) 0 32 tw) 36 32 X
    read 68 m 8 10 = 0 ∧
      (read 68 m 18 22).setWidth 256 = adrsc (adrs (layer.setWidth 256) (tree.setWidth 256) TREE 0
        (height.setWidth 256) (X >>> 224)) := by
  simp only [lb, read, write, Nat.reduceMul, Nat.reduceSub]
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

/-- Algorithms 11 and 17 step a tree index up a level as i/2 if it is even
and (i − 1)/2 if it is odd; the verifier shifts it right by one,
`x := shr(1, x)`. The same, for every index. -/
theorem index_step (i : BitVec 256) :
    (if i % 2 = 0 then i / 2 else (i - 1) / 2) = i >>> 1 := by
  bv_decide

end Verifier
