#!/usr/bin/env python3
"""Checks the verifier's WOTS+ chain code against the template it was built
from: the raw bytecode (verbatim) of every chain, and the Yul around it,
must be exactly what this script assembles, comments aside. A reviewer reads
the template below, opcode by opcode, instead of 35 blobs of hex.

    python3 -I script/check_chains.py          # fails on any difference
    python3 -I script/check_chains.py --show   # prints the template's code

Each chain c is one verbatim block, entered with its entry offset on top of
the stack and the success flag f (1) under it, and leaving the flag of its
last call. It hashes in buffer W: ADRSc at 0x41 with the hash address in its
last byte, 0x56; the payload, the chain's value, at 0x57; the input starts at
0x01, which is the flag f, so a call's 1 is the next call's input offset. Its
end goes to its slot in T, tp = 0xd6 + 16c. See the verifier's comments.
"""
import re
import sys

SRC = "src/SlhDsaSha2_128sVerifier.yul"
FIRST = "let e := or(and(shl(116, dd), "  # the chain section starts here
LAST = "// T_len over the chain ends."  # and ends before this comment

OPS = {"ADD": 0x01, "MLOAD": 0x51, "MSTORE": 0x52, "MSTORE8": 0x53, "JUMP": 0x56, "JUMPI": 0x57,
       "PC": 0x58, "GAS": 0x5A, "JUMPDEST": 0x5B, "CALLVALUE": 0x34, "RETURNDATASIZE": 0x3D,
       "SWAP3": 0x92, "STATICCALL": 0xFA, "INVALID": 0xFE}


def asm(lines):
    """Assembles 'OP' and 'PUSHn value' lines into bytes."""
    out = bytearray()
    for line in lines:
        op, *arg = line.split()
        if op.startswith("PUSH"):
            n = int(op[4:])
            out.append(0x5F + n)
            out += int(arg[0], 0).to_bytes(n, "big")
        else:
            out.append(OPS[op])
    return bytes(out)


# A step: write hash address h at 0x56, then staticcall(gas(), 2, f, 102,
# out, 32) with f, on top of the stack, as the input offset; the call's
# success flag (1) is left for the next step. (RETURNDATASIZE is 32 once a
# SHA-256 has returned; SWAP3 brings f under the four pushed arguments.)
def step(h, out=0x57, jumpdest=True):
    head = ["JUMPDEST"] if jumpdest else []
    if h == 0:
        # CALLVALUE is 0 (a call with value reverts); PUSH2 keeps 16 bytes
        addr = ["CALLVALUE", "PUSH2 0x56", "MSTORE8"]
    else:
        addr = [f"PUSH1 {h}", "PUSH1 0x56", "MSTORE8"]
    if h == 1:
        # f itself, 1, is the address; the arguments are pushed in order
        return head + ["PUSH2 0x56", "MSTORE8", "RETURNDATASIZE", "PUSH1 0x57", "PUSH1 0x66",
                       "PUSH1 1", "PUSH1 2", "GAS", "STATICCALL"]
    # the chain's end, to its T slot, always as PUSH2 (every chain's block
    # the same length); the payload 0x57 as PUSH1
    push_out = f"PUSH1 {out}" if out == 0x57 else f"PUSH2 {out}"
    return head + addr + [push_out, "PUSH1 0x66", "RETURNDATASIZE", "SWAP3", "PUSH1 2", "GAS", "STATICCALL"]


def chain(tp):
    """Chains 0..31, 33, 34: PC ADD JUMP to the entry offset, 16 j + 19 for
    digit j (the step with hash address j), or for j = 15, wrapping mod 256,
    3: digit 15's path, which copies the element itself to T."""
    code = ["PC", "ADD", "JUMP",
            # 3: digit 15
            "JUMPDEST", "PUSH1 0x57", "MLOAD", f"PUSH2 {tp}", "MSTORE", "PC", "PUSH1 249", "ADD", "JUMP",
            "INVALID", "INVALID", "INVALID"]
    for h in range(15):
        code += step(h, out=tp if h == 14 else 0x57)
    code += ["JUMPDEST"]  # 260
    return code


def chain32(tp):
    """Chain 32: its digit, the checksum's top one, is 0 or 1 (the checksum
    is at most 480). Entered with and(dd, 0x100), its digit's low bit, on top:
    JUMPI to the step with hash address 1 (offset 20) if it is 1, else on into
    step 0. No other jump lands in it, so only offset 20 is a JUMPDEST."""
    code = ["PC", "PUSH1 20", "ADD", "JUMPI"]
    for h in range(15):
        code += step(h, out=tp if h == 14 else 0x57, jumpdest=(h == 1))
    return code


def check_layout():
    """The offsets the entry arithmetic and the jumps rely on."""
    b = asm(chain(0xD6))
    assert len(b) == 261, len(b)
    assert b[3] == OPS["JUMPDEST"] and b[260] == OPS["JUMPDEST"]
    # PC at 11, + 249 = 260
    assert b[11] == OPS["PC"] and b[12:14] == bytes([0x60, 249])
    for j in range(15):
        assert b[19 + 16 * j] == OPS["JUMPDEST"], j
    # every other byte is no JUMPDEST: no other target in the block
    targets = {3, 260} | {19 + 16 * j for j in range(15)}
    i = 0
    while i < len(b):
        if b[i] == OPS["JUMPDEST"]:
            assert i in targets, i
        i += 1 + (b[i] - 0x5F if 0x60 <= b[i] <= 0x7F else 0)
    c = asm(chain32(0x2D6))
    assert c[20] == OPS["JUMPDEST"] and c[1:3] == bytes([0x60, 20])
    assert c.count(OPS["JUMPDEST"]) == 1


MASKS = {
    "even": 0xF0F0F0F0F0F0F0F0F0F0F0F0F0F0F0F000000000000000000000000000000000,
    "odd": 0x00000000000000000000000000000000F0F0F0F0F0F0F0F0F0F0F0F0F0F0F0F0,
    "top": 0x8080808080808080808080808080808080808080808080808080808080808080,
    "low": 0x7070707070707070707070707070707070707070707070707070707070707070,
    "add": 0x1313131313131313131313131313131313131313131313131313131313131313,
}


def push32(v):
    return f'verbatim_0i_1o(hex"{asm([f"PUSH32 {v}"]).hex()}")'


def expected():
    lines = [
        f'let e := or(and(shl(116, dd), {push32(MASKS["even"])}), and(shr(8, dd), {push32(MASKS["odd"])}))',
        f'e := xor(and(e, {push32(MASKS["top"])}), add(and(e, {push32(MASKS["low"])}), {push32(MASKS["add"])}))',
        "calldatacopy(0x7fe, sp, 704)",
        "mstore(0x37, or(lb, shl(64, leaf)))",
    ]
    for c in range(35):
        tp = 0xD6 + 16 * c
        if c:
            lines.append(f"mstore8(0x52, {c})")
        lines.append(f"mstore(0x57, mload({0x7FE + 16 * c:#x}))")
        if c < 32:
            # message digit c: byte c / 2 of e if c is even, 16 + (c - 1) / 2 if odd
            entry = f"byte({c // 2 if c % 2 == 0 else 16 + c // 2}, e)"
            code = chain(tp)
        elif c == 32:
            entry = "and(dd, 0x100)"
            code = chain32(tp)
        else:
            entry = {33: "byte(31, add(and(dd, 0xf0), 19))", 34: "byte(31, add(shl(4, dd), 19))"}[c]
            code = chain(tp)
        lines.append(f'f := verbatim_2i_1o(hex"{asm(code).hex()}", {entry}, f)')
    return lines


def actual():
    src = open(SRC).read()
    a = src.index(FIRST)
    a = src.rindex("\n", 0, a) + 1
    b = src.index(LAST)
    out = []
    for line in src[a:b].splitlines():
        line = line.split("//", 1)[0].strip()
        if line:
            out.append(line)
    return out


def main(args):
    check_layout()
    if args == ["--show"]:
        for name, code in (("chain c (tp = 0xd6 + 16 c)", chain(0xD6)), ("chain 32", chain32(0x2D6))):
            print(f"{name}:")
            off = 0
            for line in code:
                print(f"  {off:3d}  {line}")
                off += len(asm([line]))
        return 0
    exp, act = expected(), actual()
    if exp != act:
        for i, (e, a) in enumerate(zip(exp, act)):
            if e != a:
                print(f"{SRC}: chain code line {i} differs from the template:\n  want {e[:160]}\n  have {a[:160]}",
                      file=sys.stderr)
                break
        else:
            print(f"{SRC}: chain code has {len(act)} lines, the template {len(exp)}", file=sys.stderr)
        return 1
    print(f"the 35 WOTS+ chains in {SRC} are the template's, byte for byte")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
