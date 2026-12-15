import Std.Tactic.BVDecide
import VerifierProofs.Fips205
import VerifierProofs.Wots

/-!
# The message digest's fields

src/SlhDsaSha2_128sVerifier.yul splits H_msg's output dg (the first MGF1
block, a 32-byte word of which FIPS 205 uses the first m = 30 bytes) as

    md      := shr(88, dg)
    idxTree := and(shr(32, dg), 0x3fffffffffffff)
    idxLeaf := and(shr(16, dg), 0x1ff)

and FORS tree i's index as `and(shr(sub(156, mul(12, i)), md), 0xfff)`.
These theorems show that is Algorithm 20, lines 6-10, and Algorithm 17's
indices = base_2b(md, a, k), for every digest.
-/
namespace Verifier
open Fips205

set_option maxRecDepth 100000

def mdCode (dg : BitVec 256) : BitVec 256 := dg >>> 88
def idxTreeCode (dg : BitVec 256) : BitVec 256 := (dg >>> 32) &&& 0x3fffffffffffff
def idxLeafCode (dg : BitVec 256) : BitVec 256 := (dg >>> 16) &&& 0x1ff
def forsIndexCode (md : BitVec 256) (i : Nat) : BitVec 256 := (md >>> (156 - 12 * i)) &&& 0xfff

/-- md is toInt of digest bytes 0..20 (as base_2b reads it, the 21 bytes). -/
theorem md_correct (dg : BitVec 256) : mdCode dg = toInt dg 0 21 := by
  simp only [mdCode, toInt, byte, List.range, List.range.loop, List.foldl, Nat.reduceAdd,
    Nat.reduceSub, Nat.reduceMul]
  bv_decide

/-- idx_tree = toInt(digest[21:28], 7) mod 2^(h − h/d) = mod 2^54. -/
theorem idxTree_correct (dg : BitVec 256) :
    idxTreeCode dg = toInt dg 21 28 % 0x40000000000000 := by
  simp only [idxTreeCode, toInt, byte, List.range, List.range.loop, List.foldl, Nat.reduceAdd,
    Nat.reduceSub, Nat.reduceMul]
  bv_decide

/-- idx_leaf = toInt(digest[28:30], 2) mod 2^(h/d) = mod 2^9. -/
theorem idxLeaf_correct (dg : BitVec 256) :
    idxLeafCode dg = toInt dg 28 30 % 0x200 := by
  simp only [idxLeafCode, toInt, byte, List.range, List.range.loop, List.foldl, Nat.reduceAdd,
    Nat.reduceSub, Nat.reduceMul]
  bv_decide

/-- FORS tree i's index is base_2b(md, 12, 14)[i] (Algorithm 17, line 1),
for all 14 trees, md being the digest's first 21 bytes. -/
theorem fors_indices_correct (dg : BitVec 256) :
    (List.range 14).map (forsIndexCode (mdCode dg)) = base2b (byte dg) 12 14 := by
  simp only [forsIndexCode, mdCode, base2b, base2bGo, byte, List.range, List.range.loop,
    List.map, ↓reduceIte, Nat.reduceAdd, Nat.reduceSub, Nat.reduceMul, Nat.reduceLT,
    Nat.reducePow, List.cons.injEq, and_true]
  bv_decide

end Verifier
