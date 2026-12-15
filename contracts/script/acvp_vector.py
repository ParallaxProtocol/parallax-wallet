# Serves NIST's ACVP SLH-DSA-SHA2-128s vectors to the Foundry tests
# (vm.ffi), from the one copy the wallet keeps:
# backend/pq/testdata/acvp-sha2-128s.json.gz (see extract_acvp.py there).
#
# Every sigVer case (valid and invalid) and every sigGen signature (valid),
# for both signature interfaces: "external" (pure SLH-DSA with a context,
# FIPS 205 Algorithm 24) and "internal" (slh_verify_internal over M' as
# given, Algorithm 20). Pre-hash groups aren't in the file.
#
#   python3 -I acvp_vector.py <file> count → 0x<abi.encode(uint256 n)>
#   python3 -I acvp_vector.py <file> <i>   → 0x<abi.encode(uint256 tcId,
#       uint256 tgId, bool internal, bytes32 pk, bytes ctx, bytes message,
#       bytes signature, bool valid)>
#
# The output is always 0x-prefixed hex, which vm.ffi decodes to bytes.
import gzip
import json
import sys


def cases(path):
    with gzip.open(path, "rt") as f:
        data = json.load(f)
    out = []
    for g in data["sigVer"]:
        for t in g["tests"]:
            out.append((g, t, bytes.fromhex(t["pk"]), t["testPassed"]))
    for g in data["sigGen"]:
        for t in g["tests"]:
            # sk = SK.seed || SK.prf || PK.seed || PK.root (FIPS 205 §9.1).
            sk = bytes.fromhex(t["sk"])
            if len(sk) != 64:
                sys.exit(f"acvp_vector: tcId {t['tcId']}: sk is {len(sk)} bytes, not 64")
            out.append((g, t, sk[32:], True))
    return out


def word(n):
    return n.to_bytes(32, "big")


def encode(dynamic_at, values):
    """abi.encode of a tuple; dynamic_at lists which positions are bytes."""
    head, tail = b"", b""
    for i, v in enumerate(values):
        if i in dynamic_at:
            head += word(32 * len(values) + len(tail))
            tail += word(len(v)) + v + b"\0" * (-len(v) % 32)
        else:
            head += v
    return head + tail


def main():
    if len(sys.argv) != 3:
        sys.exit("usage: acvp_vector.py <acvp-sha2-128s.json.gz> count|<index>")
    all_cases = cases(sys.argv[1])
    if sys.argv[2] == "count":
        sys.stdout.write("0x" + word(len(all_cases)).hex())
        return
    g, t, pk, valid = all_cases[int(sys.argv[2])]
    if len(pk) != 32:
        sys.exit(f"acvp_vector: tcId {t['tcId']}: pk is {len(pk)} bytes, not 32")
    internal = g["signatureInterface"] == "internal"
    if not internal and g["signatureInterface"] != "external":
        sys.exit(f"acvp_vector: tgId {g['tgId']}: unknown interface {g['signatureInterface']!r}")
    values = [
        word(int(t["tcId"])),
        word(int(g["tgId"])),
        word(1 if internal else 0),
        pk,
        bytes.fromhex(t.get("context", "")),
        bytes.fromhex(t["message"]),
        bytes.fromhex(t["signature"]),
        word(1 if valid else 0),
    ]
    sys.stdout.write("0x" + encode({4, 5, 6}, values).hex())


if __name__ == "__main__":
    main()
