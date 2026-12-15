/-
FIPS 205 (SLH-DSA), the pieces the verifier's word arithmetic implements,
written from the standard's definitions rather than from the verifier's
code: byte strings, toInt, base_2b (Algorithm 4), the WOTS+ message digits
and checksum (Algorithm 8, lines 1-7), the address (ADRS, §4.2) and its
compressed form ADRSc (§11.2), for SLH-DSA-SHA2-128s (n = 16, h = 63,
d = 7, h' = 9, a = 12, k = 14, lg_w = 4, m = 30).

An EVM word is a `BitVec 256`. A byte string held in a word is read big
endian, byte 0 the most significant, as the EVM's memory and calldata are.
-/
namespace Fips205

/-- Byte `i` of a word, big endian. -/
def byte (w : BitVec 256) (i : Nat) : BitVec 256 :=
  (w >>> (8 * (31 - i))) &&& 0xff

/-- toInt(X[a : b]) for the bytes a..b-1 of a word (FIPS 205 Algorithm 1). -/
def toInt (w : BitVec 256) (a b : Nat) : BitVec 256 :=
  (List.range (b - a)).foldl (fun acc j => acc * 256 + byte w (a + j)) 0

/-- base_2b (Algorithm 4) from its loop state: `outLen` outputs still to
make, the next input byte `i`, the bits held, and `total`. Algorithm 4's
while loop reads bytes until at least b bits are held; for b ≤ 16 that is
at most two, so it is written as two cases. -/
def base2bGo (X : Nat → BitVec 256) (b : Nat) :
    (outLen i bits : Nat) → (total : BitVec 256) → List (BitVec 256)
  | 0, _, _, _ => []
  | n + 1, i, bits, total =>
    if bits < b then
      if bits + 8 < b then
        let total := (((total <<< 8) + X i) <<< 8) + X (i + 1)
        ((total >>> (bits + 16 - b)) &&& BitVec.ofNat 256 (2 ^ b - 1)) :: base2bGo X b n (i + 2) (bits + 16 - b) total
      else
        let total := (total <<< 8) + X i
        ((total >>> (bits + 8 - b)) &&& BitVec.ofNat 256 (2 ^ b - 1)) :: base2bGo X b n (i + 1) (bits + 8 - b) total
    else
      ((total >>> (bits - b)) &&& BitVec.ofNat 256 (2 ^ b - 1)) :: base2bGo X b n i (bits - b) total

/-- base_2b(X, b, outLen) (Algorithm 4), X given byte by byte, b ≤ 16. -/
def base2b (X : Nat → BitVec 256) (b outLen : Nat) : List (BitVec 256) :=
  base2bGo X b outLen 0 0 0

/-- The WOTS+ message M (16 bytes) held in the low 128 bits of a word,
as the verifier holds it (shr(128, ...)): byte i of M. -/
def msgByte (m : BitVec 256) (i : Nat) : BitVec 256 := byte m (16 + i)

/-- Algorithm 8, lines 1-4: csum = Σ (w - 1 - msg[i]) over the 32 digits. -/
def csum (m : BitVec 256) : BitVec 256 :=
  (base2b (msgByte m) 4 32).foldl (fun acc d => acc + (15 - d)) 0

/-- Algorithm 8, lines 1-7: the 35 digits, msg ‖ base_2b(toByte(csum ≪ 4, 2), 4, 3). -/
def digits (m : BitVec 256) : List (BitVec 256) :=
  let c := csum m <<< 4
  base2b (msgByte m) 4 32 ++ base2b (fun i => byte c (30 + i)) 4 3

/-- The 32-byte ADRS (§4.2): layer (4 bytes), tree (12), type (4), then
three 4-byte words whose meaning depends on the type. -/
def adrs (layer tree type w1 w2 w3 : BitVec 256) : BitVec 256 :=
  ((layer &&& 0xffffffff) <<< 224) ||| ((tree &&& ((1 <<< 96) - 1)) <<< 128) |||
  ((type &&& 0xffffffff) <<< 96) ||| ((w1 &&& 0xffffffff) <<< 64) |||
  ((w2 &&& 0xffffffff) <<< 32) ||| (w3 &&& 0xffffffff)

/-- ADRSc = ADRS[3] ‖ ADRS[8:16] ‖ ADRS[19] ‖ ADRS[20:32] (§11.2), 22 bytes,
held in the low 176 bits of a word. -/
def adrsc (A : BitVec 256) : BitVec 256 :=
  (byte A 3 <<< 168) ||| (toInt A 8 16 <<< 104) ||| (byte A 19 <<< 96) ||| toInt A 20 32

/-- Address types (§4.2). -/
def WOTS_HASH : BitVec 256 := 0
def WOTS_PK : BitVec 256 := 1
def TREE : BitVec 256 := 2
def FORS_TREE : BitVec 256 := 3
def FORS_ROOTS : BitVec 256 := 4

end Fips205
