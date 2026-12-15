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

/-- Writes the `k`-byte value `v` at byte `p` of an `n`-byte window, which
must hold it whole (p + k ≤ n): every theorem's window is chosen so. -/
def write (n : Nat) (mem : BitVec (8 * n)) (p k : Nat) (v : BitVec (8 * k)) : BitVec (8 * n) :=
  let pos := 8 * (n - p - k)
  let mask : BitVec (8 * n) := ((BitVec.allOnes (8 * k)).setWidth (8 * n)) <<< pos
  (mem &&& ~~~mask) ||| ((v.setWidth (8 * n)) <<< pos)

/-- Reads `k` bytes at byte `p` of an `n`-byte window. -/
def read (n : Nat) (mem : BitVec (8 * n)) (p k : Nat) : BitVec (8 * k) :=
  (mem >>> (8 * (n - p - k))).setWidth (8 * k)

/-!
## H_msg's input

    mstore(0x7fe, calldataload(s))                       -- R, then 16 more bytes
    mstore(0x80e, pk)                                    -- over those: PK.seed, PK.root
    staticcall(..., 0x7fe, add(48, mLen), 0x81e, 32)    -- reads R ‖ PK.seed ‖ PK.root ‖ M'
    mstore(0x83e, 0)
    staticcall(..., 0x7fe, 68, 0x7fe, 32)               -- reads R ‖ PK.seed ‖ inner ‖ 0^4

with M' already at 0x82e (the dispatch writes it first). The window is
0x7fe..0x87e, 128 bytes.
-/

theorem hmsg_inputs (mem : BitVec 1024) (sig0 pk inner : BitVec 256) :
    let r : BitVec 128 := sig0.extractLsb' 128 128
    let m1 := write 128 mem 0 32 sig0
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

/-- `verify` decodes its two arguments inline: with `kRel`, `sRel` their
offset words, it goes on only if `or(kRel, sRel) < 2^32`, which is both
below 2^32, and then none of `add(kRel, 4)`, `add(sRel, 4)`,
`add(add(kRel, 0x24), 32)` and `add(add(sRel, 0x24), 7856)` can wrap: the
length words read are the arguments' own, and the bounds compared with
calldatasize() are the true ends of the key and the signature. -/
theorem verify_args_no_wrap (kRel sRel : BitVec 256) (h : (kRel ||| sRel) < 0x100000000) :
    kRel < 0x100000000 ∧ sRel < 0x100000000 ∧
      kRel + 4 ≥ kRel ∧ sRel + 4 ≥ sRel ∧
      (kRel + 0x24) + 32 ≥ kRel ∧ (sRel + 0x24) + 7856 ≥ sRel := by
  bv_decide

end Verifier
