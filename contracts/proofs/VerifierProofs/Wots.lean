import Std.Tactic.BVDecide
import VerifierProofs.Fips205

/-!
# WOTS+ digits

src/SlhDsaSha2_128sVerifier.yul turns the node a layer signs into the 35
chain lengths with `wotsDigits` and the chain loop's `and(shr(136, dd), 15)`,
`dd := shl(4, dd)`. These theorems show that is FIPS 205 Algorithm 8's
digits for every 16-byte node, and that no node needs more than the 510
chain steps a layer that VERIFY_GAS_BOUND is measured with.

The node is m = shr(128, mload(0x56)): a 128-bit number in a 256-bit word.
-/
namespace Verifier

set_option maxRecDepth 100000
set_option maxHeartbeats 1000000
open Fips205

/-- Unfolds FIPS 205's definitions over concrete lengths into one formula. -/
macro "unfold_fips" : tactic =>
  `(tactic| simp only [base2b, base2bGo, msgByte, byte,
      csum, digits, toInt, List.range, List.range.loop, List.foldl, List.map, List.nil_append,
      List.cons_append, List.append_nil, ↓reduceIte, Nat.reduceAdd, Nat.reduceSub, Nat.reduceMul, Nat.reduceLT, Nat.reducePow,
      List.cons.injEq, and_true])

/-- `wotsDigits`: the checksum, its nibble sum computed without a loop. -/
def csumCode (m : BitVec 256) : BitVec 256 :=
  let y := (m &&& 0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f) + ((m >>> 4) &&& 0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f)
  let y := (y &&& 0x00ff00ff00ff00ff00ff00ff00ff00ff) + ((y >>> 8) &&& 0x00ff00ff00ff00ff00ff00ff00ff00ff)
  480 - (((y * 0x00010001000100010001000100010001) >>> 112) &&& 0xffff)

/-- `wotsDigits`: the 35 digits as one number, `or(shl(12, m), csum)`. -/
def digitsCode (m : BitVec 256) : BitVec 256 := (m <<< 12) ||| csumCode m

/-- The chain loop's digit for chain i: dd starts as the digits, shifts
left 4 per chain, and each chain reads `and(shr(136, dd), 15)`. -/
def chainDigit (dd : BitVec 256) (i : Nat) : BitVec 256 := ((dd <<< (4 * i)) >>> 136) &&& 15

/-- The checksum is Algorithm 8's: Σ (15 − msg[i]) over the 32 digits. -/
theorem csum_correct (x : BitVec 128) :
    csumCode (x.setWidth 256) = csum (x.setWidth 256) := by
  simp only [csumCode]
  unfold_fips
  bv_decide

/-- Chain i runs from FIPS 205's digit i, for all 35 chains: the 32 of the
message and the 3 of the checksum. -/
theorem chain_digits_correct (x : BitVec 128) :
    (List.range 35).map (chainDigit (digitsCode (x.setWidth 256))) = digits (x.setWidth 256) := by
  unfold_fips
  simp only [chainDigit, digitsCode, csumCode, Nat.reduceMul]
  bv_decide

/-- The chain steps a layer runs, Σ (15 − digit), for the digits as the
chain loop reads them from dd. -/
def stepsCode (dd : BitVec 256) : BitVec 256 :=
  (List.range 35).foldl (fun acc i => acc + (15 - chainDigit dd i)) 0

/-- No node needs more than 510 chain steps. -/
theorem steps_le_510 (x : BitVec 128) : stepsCode (digitsCode (x.setWidth 256)) ≤ 510 := by
  simp only [stepsCode, chainDigit, digitsCode, csumCode, List.range, List.range.loop,
    List.foldl, Nat.reduceMul]
  bv_decide

/-- The forced worst case (script/gen-test-copies.sh sets dd := 480) is the
node 0's digits, which need exactly 510 steps: every message chain at full
length, the checksum's digits 1, 14 and 0. -/
theorem forced_worst_case :
    digitsCode 0 = 480 ∧ stepsCode 480 = 510 := by
  simp only [stepsCode, chainDigit, digitsCode, csumCode, List.range, List.range.loop,
    List.foldl, Nat.reduceMul]
  bv_decide

end Verifier
