# usage: python3 splice.py <dumpdir>   Puts each open change's verbatim stored proof (<phase>.proofs.jsonl) in its
# <phase>.findings.jsonl line, in place of the one MySQL's JSON type rewrote.
import json, sys, glob, os
d = sys.argv[1]
dec = json.JSONDecoder()
tot = {}
for f in sorted(glob.glob(os.path.join(d, "*.findings.jsonl"))):
    phase = f[: -len(".findings.jsonl")]
    pf = phase + ".proofs.jsonl"
    proofs = {}
    if os.path.exists(pf):
        for l in open(pf):
            l = l.strip()
            if l:
                o = json.loads(l)
                proofs[o["fingerprint"]] = o["proof_text"]
    out, n, miss = [], 0, 0
    for line in open(f):
        line = line.rstrip("\n")
        key = '"proof": '
        i = line.find(key)
        if i < 0 or line[i + len(key):].startswith("null"):
            out.append(line); continue
        _, end = dec.raw_decode(line, i + len(key))
        fp = json.loads(line)["fingerprint"]
        if fp in proofs:
            line = line[: i + len(key)] + proofs[fp] + line[end:]; n += 1
        else:
            line = line[: i + len(key)] + "null" + line[end:]; miss += 1
        out.append(line)
    open(f, "w").write("\n".join(out) + ("\n" if out else ""))
    tot[os.path.basename(phase)] = (n, miss)
for k, v in tot.items():
    if v != (0, 0): print(k, "spliced", v[0], "missing", v[1])
