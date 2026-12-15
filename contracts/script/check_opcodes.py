#!/usr/bin/env python3
"""Fails if any contract's bytecode contains an opcode Parallax (Berlin)
doesn't have (docs/virtual-sphincsplus-spec.md §3, §25 item 4). The code is disassembled, so a
forbidden byte inside PUSH data isn't flagged.

Code named with a "stateless:" prefix (a verifier's runtime code, §8) is
also refused any opcode that reads or changes state or depends on the block
or the transaction: storage, logs, calls other than STATICCALL, contract
creation, SELFDESTRUCT, balances, other contracts' code, and the block and
transaction fields. A verifier built that way answers the same in a
simulation as on chain, whatever block it runs in.

Usage: check_opcodes.py [stateless:]<name>=<0x hex> ...   or   check_opcodes.py --self-test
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

STATEFUL = {
    0x31: "BALANCE",
    0x32: "ORIGIN",
    0x33: "CALLER",
    0x3A: "GASPRICE",
    0x3B: "EXTCODESIZE",
    0x3C: "EXTCODECOPY",
    0x3F: "EXTCODEHASH",
    0x40: "BLOCKHASH",
    0x41: "COINBASE",
    0x42: "TIMESTAMP",
    0x43: "NUMBER",
    0x44: "DIFFICULTY",
    0x45: "GASLIMIT",
    0x46: "CHAINID",
    0x47: "SELFBALANCE",
    0x54: "SLOAD",
    0x55: "SSTORE",
    0xA0: "LOG0",
    0xA1: "LOG1",
    0xA2: "LOG2",
    0xA3: "LOG3",
    0xA4: "LOG4",
    0xF0: "CREATE",
    0xF1: "CALL",
    0xF2: "CALLCODE",
    0xF4: "DELEGATECALL",
    0xF5: "CREATE2",
    0xFF: "SELFDESTRUCT",
}


def scan(code: bytes, forbidden=FORBIDDEN):
    """Yields (offset, name) of each forbidden opcode, walking PUSH data."""
    i = 0
    while i < len(code):
        op = code[i]
        if op in forbidden:
            yield i, forbidden[op]
        if 0x60 <= op <= 0x7F:  # PUSH1..PUSH32
            i += op - 0x5F
        i += 1


def self_test():
    assert list(scan(bytes.fromhex("5f00"))) == [(0, "PUSH0")]
    assert list(scan(bytes.fromhex("605f00"))) == [], "PUSH data flagged"
    assert list(scan(bytes.fromhex("7f" + "5f" * 32 + "5e"))) == [(33, "MCOPY")]
    assert list(scan(bytes.fromhex("6000485c5d"))) == [(2, "BASEFEE"), (3, "TLOAD"), (4, "TSTORE")]
    assert list(scan(bytes.fromhex("61"))) == [], "truncated PUSH"
    both = FORBIDDEN | STATEFUL
    assert list(scan(bytes.fromhex("5455fa5a34"), both)) == [(0, "SLOAD"), (1, "SSTORE")]
    assert list(scan(bytes.fromhex("6054f1"), both)) == [(2, "CALL")], "PUSH data flagged"
    assert list(scan(bytes.fromhex("5f42a0"))) == [(0, "PUSH0")], "stateful flagged without stateless:"
    print("check_opcodes self-test ok")


def main(args):
    if args == ["--self-test"]:
        self_test()
        return 0
    bad = 0
    for arg in args:
        stateless = arg.startswith("stateless:")
        name, _, hexcode = arg.removeprefix("stateless:").partition("=")
        code = bytes.fromhex(hexcode.removeprefix("0x"))
        found = list(scan(code, FORBIDDEN | STATEFUL if stateless else FORBIDDEN))
        for off, op in found:
            print(f"{name}: {op} at byte {off}")
        bad += len(found)
        clean = "berlin-clean, stateless" if stateless else "berlin-clean"
        print(f"{name}: {len(code)} bytes, {'FORBIDDEN OPCODES' if found else clean}")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
