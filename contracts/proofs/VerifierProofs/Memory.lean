import Std.Tactic.BVDecide

/-!
# Memory layouts, the root comparison and strict decoding

A window of the verifier's memory is a bit vector, byte 0 the most
significant, as EVM memory reads big endian. `mstore`, `calldatacopy` and
precompile outputs overwrite bytes of it; everything else is left as it
was. Each theorem states what the bytes a hash reads hold after the
verifier's writes, for every prior content of the window.
-/
namespace Verifier

/-- Writes the `k`-byte value `v` at byte `p` of an `n`-byte window. -/
def write (n : Nat) (mem : BitVec (8 * n)) (p k : Nat) (v : BitVec (8 * k)) : BitVec (8 * n) :=
  let pos := 8 * (n - p - k)
  let mask : BitVec (8 * n) := ((BitVec.allOnes (8 * k)).setWidth (8 * n)) <<< pos
  (mem &&& ~~~mask) ||| ((v.setWidth (8 * n)) <<< pos)

/-- Reads `k` bytes at byte `p` of an `n`-byte window. -/
def read (n : Nat) (mem : BitVec (8 * n)) (p k : Nat) : BitVec (8 * k) :=
  (mem >>> (8 * (n - p - k))).setWidth (8 * k)

/-!
## The order of a node and its authentication-path node

Before each H on a FORS or authentication path the verifier does

    mstore(0x66, mload(0x56))
    calldatacopy(sub(0x66, shl(4, and(x, 1))), off, 16)

and H hashes 32 bytes from 0x56: the node first if the index bit is 0,
the auth node first if it is 1 (Algorithm 11, lines 4-10; Algorithm 17,
lines 7-13). The window is 0x56..0x86, 48 bytes; the node is the first 16
bytes of the previous output at 0x56, the rest is whatever was there.
-/

/-- The calldatacopy's destination is 0x66 (the second half) when the
index bit is 0 and 0x56 (the first half) when it is 1. -/
theorem auth_offset (x : BitVec 256) :
    0x66 - ((x &&& 1) <<< 4) = (if x &&& 1 = 0 then (0x66 : BitVec 256) else 0x56) := by
  bv_decide

theorem payload_order (mem : BitVec 384) (auth : BitVec 128) (bit : Bool) :
    let node := read 48 mem 0 16
    let m1 := write 48 mem 16 32 (read 48 mem 0 32)
    let m2 := write 48 m1 (if bit then 0 else 16) 16 auth
    read 48 m2 0 32 = (if bit then auth ++ node else node ++ auth) := by
  cases bit <;> simp only [read, write, Bool.false_eq_true, ↓reduceIte, Nat.reduceMul,
    Nat.reduceSub] <;> bv_decide

/-!
## H_msg's input

    mstore(0x3a0, shl(128, shr(128, calldataload(s))))   -- R, then 16 zeros
    mstore(0x3b0, pk)
    staticcall(..., 0x3a0, add(48, mLen), 0x3c0, 32)    -- reads R ‖ PK.seed ‖ PK.root ‖ M'
    mstore(0x3e0, 0)
    staticcall(..., 0x3a0, 68, 0x3a0, 32)               -- reads R ‖ PK.seed ‖ inner ‖ 0^4

with M' already at 0x3d0 (verify writes it first). The window is
0x3a0..0x420, 128 bytes.
-/

theorem hmsg_inputs (mem : BitVec 1024) (sig0 pk inner : BitVec 256) :
    let r : BitVec 128 := sig0.extractLsb' 128 128
    let m1 := write 128 mem 0 32 ((sig0 >>> 128) <<< 128)
    let m2 := write 128 m1 16 32 pk
    let m3 := write 128 m2 32 32 inner
    let m4 := write 128 m3 64 32 0
    -- the first hash reads R ‖ PK.seed ‖ PK.root, then M' as it was
    read 128 m2 0 48 = r ++ pk ∧ read 128 m2 48 80 = read 128 mem 48 80 ∧
    -- the second reads R ‖ PK.seed ‖ inner ‖ toByte(0, 4)
    read 128 m4 0 68 = r ++ pk.extractLsb' 128 128 ++ inner ++ (0 : BitVec 32) := by
  simp only [read, write, Nat.reduceMul, Nat.reduceSub, Nat.reduceAdd]
  bv_decide

/-!
## The root comparison

    ok := eq(shr(128, mload(0x56)), and(pk, 0xffffffffffffffffffffffffffffffff))

accepts exactly when the top layer's root, the first 16 bytes at 0x56, is
PK.root, the last 16 bytes of the key: all 128 bits are compared.
-/

theorem root_comparison (w pk : BitVec 256) :
    (w >>> 128 = pk &&& 0xffffffffffffffffffffffffffffffff) ↔
      w.extractLsb' 128 128 = pk.extractLsb' 0 128 := by
  bv_decide

/-!
## Strict decoding

`bytesArg` accepts an argument only if its offset `rel` and length `l` are
below 2^32 and `add(off, l) <= calldatasize()`, with `off = 4 + rel + 32`.
Under those bounds the sum can't wrap around 2^256, so the comparison is the
true one: the whole argument lies within the calldata.
-/

theorem bytes_arg_no_wrap (rel l : BitVec 256) (hr : rel < 0x100000000) (hl : l < 0x100000000) :
    let off := 4 + rel + 32
    off + l ≥ off ∧ off + l ≥ l ∧ off ≥ rel := by
  bv_decide

end Verifier
