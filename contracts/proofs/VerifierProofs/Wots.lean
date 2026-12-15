import Std.Tactic.BVDecide
import VerifierProofs.Fips205

/-!
# WOTS+ digits and the chains' entry offsets

src/SlhDsaSha2_128sVerifier.yul turns the node a layer signs into its 35
digits with `wotsDigits`, then each chain's entry offset into its raw
bytecode: for message digit c, byte c/2 (c even) or 16 + (c−1)/2 (c odd) of
the word `e`; for chains 33 and 34, the low byte of a sum taken from dd;
chain 32 jumps on `and(dd, 0x100)`. script/check_chains.py holds each
chain's code to a template in which offset 16 j + 19 is the step with hash
address j (j < 15) and offset 3 is digit 15's path, which runs no step.

These theorems show the digits are FIPS 205 Algorithm 8's for every
16-byte node, and each chain's entry offset is (16 · digit + 19) mod 256 for
its FIPS 205 digit: so each chain runs exactly the steps digit..14. They also
show no node needs more than 510 chain steps a layer, the forced worst case
VERIFY_GAS_BOUND is measured with.

The node is m = shr(128, mload(0x56)): a 128-bit number in a 256-bit word.
-/
namespace Verifier

set_option maxRecDepth 100000
set_option maxHeartbeats 1000000
open Fips205

/-- Unfolds FIPS 205's definitions over concrete lengths into one formula. -/
macro "unfold_fips" : tactic =>
  `(tactic| simp only [base2b, base2bGo, msgByte, byte, csum, digits, toInt, List.range,
      List.range.loop, List.foldl, List.map, List.nil_append, List.cons_append, List.append_nil,
      ↓reduceIte, Nat.reduceAdd, Nat.reduceSub, Nat.reduceMul, Nat.reduceLT, Nat.reducePow,
      Nat.reduceDiv, Nat.reduceMod, Nat.reduceEqDiff, List.cons.injEq, and_true, List.getD_cons_zero,
      List.getD_cons_succ])

/-- `wotsDigits`'s y: the nibble-pair sums, 16 byte lanes, mod 65535. -/
def lanesMod (m : BitVec 256) : BitVec 256 :=
  ((m &&& 0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f) + ((m >>> 4) &&& 0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f)) % 0xffff

/-- `wotsDigits`: the checksum, `sub(sub(480, and(y, 0xff)), shr(8, y))`. -/
def csumCode (m : BitVec 256) : BitVec 256 :=
  480 - (lanesMod m &&& 0xff) - (lanesMod m >>> 8)

/-- `wotsDigits`: the 35 digits as one number, `or(shl(12, m), csum)`. -/
def digitsCode (m : BitVec 256) : BitVec 256 := (m <<< 12) ||| csumCode m

/-- The EVM's BYTE opcode: byte i of a word, big endian. -/
def evmByte (i : Nat) (w : BitVec 256) : BitVec 256 := (w >>> (8 * (31 - i))) &&& 0xff

/-- The word `e` of entry offsets for the 32 message digits. -/
def eCode (dd : BitVec 256) : BitVec 256 :=
  let e := ((dd <<< 116) &&& 0xf0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f000000000000000000000000000000000) |||
    ((dd >>> 8) &&& 0x00000000000000000000000000000000f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0)
  (e &&& 0x8080808080808080808080808080808080808080808080808080808080808080) ^^^
    ((e &&& 0x7070707070707070707070707070707070707070707070707070707070707070) +
      0x1313131313131313131313131313131313131313131313131313131313131313)

/-- Chain c's entry offset, as the verifier passes it to the chain's code
(chain 32's is handled apart). -/
def entryCode (dd : BitVec 256) (c : Nat) : BitVec 256 :=
  if c < 32 then evmByte (if c % 2 = 0 then c / 2 else 16 + c / 2) (eCode dd)
  else if c = 33 then evmByte 31 ((dd &&& 0xf0) + 19)
  else evmByte 31 ((dd <<< 4) + 19)

/-- What the template needs: (16 · digit + 19) mod 256. -/
def entryFor (d : BitVec 256) : BitVec 256 := (16 * d + 19) &&& 0xff

/-- The checksum's mod 65535: the 16 byte lanes of the nibble-pair sums
(each at most 30) taken mod 65535 are the sum of the even lanes plus 256
times the sum of the odd ones, as 256^2 = 1 mod 65535 and each sum is at
most 240. Stated with the two sums as multiplications, the form the
theorems below take it in. -/
theorem lanesMod_eq (x : BitVec 128) :
    lanesMod (x.setWidth 256) =
      let y := ((x.setWidth 256) &&& 0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f) +
        (((x.setWidth 256) >>> 4) &&& 0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f)
      ((((y &&& 0x00ff00ff00ff00ff00ff00ff00ff00ff) * 0x00010001000100010001000100010001) >>> 112) &&& 0xffff) +
        256 * (((((y >>> 8) &&& 0x00ff00ff00ff00ff00ff00ff00ff00ff) * 0x00010001000100010001000100010001) >>> 112) &&& 0xffff) := by
  simp only [lanesMod]
  bv_decide

/-- The checksum is Algorithm 8's: Σ (15 − msg[i]) over the 32 digits. -/
theorem csum_correct (x : BitVec 128) :
    csumCode (x.setWidth 256) = csum (x.setWidth 256) := by
  simp only [csumCode, lanesMod_eq]
  unfold_fips
  bv_decide (config := { timeout := 600 })

/-- Every chain but 32 enters at (16 · d + 19) mod 256 for its FIPS 205
digit d: the 32 message digits and the checksum's last two. -/
theorem entries_correct (x : BitVec 128) :
    [0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25,
      26, 27, 28, 29, 30, 31, 33, 34].map (entryCode (digitsCode (x.setWidth 256))) =
    [0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25,
      26, 27, 28, 29, 30, 31, 33, 34].map (fun c => entryFor ((digits (x.setWidth 256)).getD c 0)) := by
  simp only [List.map]
  simp only [entryCode, eCode, evmByte, entryFor, digitsCode, csumCode, lanesMod_eq]
  unfold_fips
  bv_decide (config := { timeout := 600 })

/-- Chain 32's digit, the checksum's top one, is 0 or 1, and its code's
JUMPI condition `and(dd, 0x100)` is nonzero exactly when it is 1 (then the
step with hash address 0 is skipped). -/
theorem chain32_correct (x : BitVec 128) :
    let d := (digits (x.setWidth 256)).getD 32 0
    d ≤ 1 ∧ ((digitsCode (x.setWidth 256) &&& 0x100) ≠ 0 ↔ d = 1) := by
  simp only [digitsCode, csumCode, lanesMod_eq]
  unfold_fips
  bv_decide (config := { timeout := 600 })

/-- The chain steps a layer runs, Σ (15 − digit) over FIPS 205's digits. -/
def steps (m : BitVec 256) : BitVec 256 :=
  (digits m).foldl (fun acc d => acc + (15 - d)) 0

/-- No node needs more than 510 chain steps. -/
theorem steps_le_510 (x : BitVec 128) : steps (x.setWidth 256) ≤ 510 := by
  simp only [steps]
  unfold_fips
  bv_decide

/-- The forced worst case (script/gen-test-copies.sh makes dd 480 when it
runs) is the node 0's digits, which need exactly 510 steps: every message
chain at full length, the checksum's digits 1, 14 and 0. -/
theorem forced_worst_case : digitsCode 0 = 480 ∧ steps 0 = 510 := by
  refine ⟨by decide, ?_⟩
  simp only [steps]
  unfold_fips
  bv_decide

end Verifier
