# Makes openssl-sha2-128s.json: SLH-DSA-SHA2-128s signatures by OpenSSL
# (3.5 or later), a third implementation beside circl and the wallet's own
# slhref, for the account's context (docs/virtual-sphincsplus-spec.md §5.1).
# The wallet (verifier_diff_test.go) replays the file, and so does the
# verifier's own repository (slh-dsa-sha2-128s-evm, test/Verifier.t.sol),
# from its copy; CI doesn't need OpenSSL.
#
# For each of 3 fresh keys: 3 randomized (hedged) and 1 deterministic
# signature over random 32-byte digests with "parallax/account/v1", all
# valid; and 3 that must be refused: signed with "parallax/account/v2",
# signed with no context, and a valid signature checked against another
# digest. OpenSSL checks each case itself before it is written.
#
# Usage: python3 -I gen_openssl.py <out.json>
import json
import os
import subprocess
import sys
import tempfile

ALG = "SLH-DSA-SHA2-128s"
CTX = "parallax/account/v1"


def run(*args, data=None):
    return subprocess.run(["openssl", *args], input=data, capture_output=True, check=True).stdout


def sign(d, key, msg, ctx, deterministic=False):
    m = os.path.join(d, "m.bin")
    with open(m, "wb") as f:
        f.write(msg)
    opts = ["-pkeyopt", f"hexcontext-string:{ctx.encode().hex()}"] if ctx else []
    if deterministic:
        opts += ["-pkeyopt", "deterministic:1"]
    return run("pkeyutl", "-sign", "-inkey", key, "-rawin", "-in", m, *opts)


def verifies(d, pub, msg, sig, ctx):
    m, s = os.path.join(d, "m.bin"), os.path.join(d, "s.bin")
    with open(m, "wb") as f:
        f.write(msg)
    with open(s, "wb") as f:
        f.write(sig)
    opts = ["-pkeyopt", f"hexcontext-string:{ctx.encode().hex()}"] if ctx else []
    r = subprocess.run(
        ["openssl", "pkeyutl", "-verify", "-pubin", "-inkey", pub, "-rawin", "-in", m, "-sigfile", s, *opts],
        capture_output=True,
    )
    return r.returncode == 0


def main():
    if len(sys.argv) != 2:
        sys.exit("usage: gen_openssl.py <out.json>")
    version = run("version").decode().strip()
    vectors = []
    with tempfile.TemporaryDirectory() as d:
        for k in range(3):
            key, pub = os.path.join(d, f"k{k}.pem"), os.path.join(d, f"p{k}.pem")
            run("genpkey", "-algorithm", ALG, "-out", key)
            run("pkey", "-in", key, "-pubout", "-out", pub)
            pk = run("pkey", "-in", key, "-pubout", "-outform", "DER")[-32:]

            def add(digest, sig, valid, note):
                if verifies(d, pub, digest, sig, CTX) != valid:
                    sys.exit(f"gen_openssl: OpenSSL disagrees with the case: {note}")
                if len(sig) != 7856:
                    sys.exit(f"gen_openssl: {len(sig)}-byte signature: {note}")
                vectors.append(
                    {"pk": "0x" + pk.hex(), "digest": "0x" + digest.hex(), "signature": "0x" + sig.hex(),
                     "valid": valid, "note": f"key {k}: {note}"}
                )

            for i in range(3):
                digest = os.urandom(32)
                add(digest, sign(d, key, digest, CTX), True, f"randomized {i}")
            digest = os.urandom(32)
            add(digest, sign(d, key, digest, CTX, deterministic=True), True, "deterministic")
            digest = os.urandom(32)
            add(digest, sign(d, key, digest, "parallax/account/v2"), False, "context v2")
            add(digest, sign(d, key, digest, ""), False, "no context")
            add(os.urandom(32), sign(d, key, digest, CTX), False, "another digest")
    with open(sys.argv[1], "w") as f:
        json.dump({"source": version, "count": len(vectors), "vectors": vectors}, f, indent=2)
        f.write("\n")


if __name__ == "__main__":
    main()
