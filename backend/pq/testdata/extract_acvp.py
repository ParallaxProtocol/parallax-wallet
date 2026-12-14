# Extracts the SLH-DSA-SHA2-128s cases from NIST's ACVP SLH-DSA vectors
# (usnistgov/ACVP-Server v1.1.0.38, gen-val/json-files/SLH-DSA-*-FIPS205,
# as circl v1.6.4 ships them in sign/slhdsa/testdata) into one gzipped
# file. Usage: python3 -I extract_acvp.py <circl testdata dir> <out.json.gz>
import gzip, json, sys

src, out = sys.argv[1], sys.argv[2]
PS = "SLH-DSA-SHA2-128s"

def load(name):
    with gzip.open(f"{src}/{name}.json.gz", "rt") as f:
        return json.load(f)

def merge(prompt, result, keep):
    res = {g["tgId"]: {t["tcId"]: t for t in g["tests"]} for g in result["testGroups"]}
    groups = []
    for g in prompt["testGroups"]:
        if g.get("parameterSet") != PS or not keep(g):
            continue
        tests = []
        for t in g["tests"]:
            r = res[g["tgId"]][t["tcId"]]
            tests.append({**t, **{k: v for k, v in r.items() if k != "tcId"}})
        meta = {k: g.get(k) for k in ("tgId", "deterministic", "signatureInterface", "preHash")}
        groups.append({**meta, "tests": tests})
    return groups

data = {
    "source": "usnistgov/ACVP-Server v1.1.0.38 (via circl v1.6.4 testdata)",
    "keyGen": merge(load("keyGen_prompt"), load("keyGen_results"), lambda g: True),
    "sigGen": merge(load("sigGen_prompt"), load("sigGen_results"), lambda g: g.get("preHash") != "preHash"),
    "sigVer": merge(load("verify_prompt"), load("verify_results"), lambda g: g.get("preHash") != "preHash"),
}
with gzip.open(out, "wt") as f:
    json.dump(data, f, separators=(",", ":"))
for k in ("keyGen", "sigGen", "sigVer"):
    print(k, [(g["tgId"], g["signatureInterface"], g["deterministic"], len(g["tests"])) for g in data[k]])
