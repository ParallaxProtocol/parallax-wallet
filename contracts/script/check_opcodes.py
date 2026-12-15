#!/usr/bin/env python3
"""Fails if any contract's bytecode contains an opcode Parallax (Berlin)
doesn't have (docs/virtual-sphincsplus-spec.md §3, §25 item 4). The code is disassembled, so a
forbidden byte inside PUSH data isn't flagged.

Usage: check_opcodes.py <name>=<0x hex> ...   or   check_opcodes.py --self-test
"""
import sys

FORBIDDEN = {
    0x48: "BASEFEE",
    0x49: "BLOBHASH",
    0x4A: "BLOBBASEFEE",
    0x5C: "TLOAD",
    0x5D: "TSTORE",
    0x5E: "MCOPY",
    0x5F: "PUSH0",
}


def scan(code: bytes):
    """Yields (offset, name) of each forbidden opcode, walking PUSH data."""
    i = 0
    while i < len(code):
        op = code[i]
        if op in FORBIDDEN:
            yield i, FORBIDDEN[op]
        if 0x60 <= op <= 0x7F:  # PUSH1..PUSH32
            i += op - 0x5F
        i += 1


def self_test():
    assert list(scan(bytes.fromhex("5f00"))) == [(0, "PUSH0")]
    assert list(scan(bytes.fromhex("605f00"))) == [], "PUSH data flagged"
    assert list(scan(bytes.fromhex("7f" + "5f" * 32 + "5e"))) == [(33, "MCOPY")]
    assert list(scan(bytes.fromhex("6000485c5d"))) == [(2, "BASEFEE"), (3, "TLOAD"), (4, "TSTORE")]
    assert list(scan(bytes.fromhex("61"))) == [], "truncated PUSH"
    print("check_opcodes self-test ok")


def main(args):
    if args == ["--self-test"]:
        self_test()
        return 0
    bad = 0
    for arg in args:
        name, _, hexcode = arg.partition("=")
        code = bytes.fromhex(hexcode.removeprefix("0x"))
        found = list(scan(code))
        for off, op in found:
            print(f"{name}: {op} at byte {off}")
        bad += len(found)
        print(f"{name}: {len(code)} bytes, {'FORBIDDEN OPCODES' if found else 'berlin-clean'}")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
