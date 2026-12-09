#!/usr/bin/env python3
"""Idle after a restart: the mean memory and CPU of a stack's containers, from the samples taken
10 minutes or more after T1 (the start).

  idle_summary.py SAMPLES.jsonl OUT.json T1
"""
import json
import sys

MB = 1 << 20


def main():
    rows = [json.loads(l) for l in open(sys.argv[1])]
    t1 = float(sys.argv[3])
    rows = [r for r in rows if r["t"] >= t1 + 600 and r["c"]]
    names = rows[-1]["c"].keys()
    out = {"window_s": round(rows[-1]["t"] - rows[0]["t"]), "per_container": {}}
    for n in names:
        pts = [r["c"][n] for r in rows if n in r["c"]]
        out["per_container"][n] = {
            "used_mb": round(sum(p["cur"] - p.get("inactive_file", 0) for p in pts) / len(pts) / MB),
            "anon_mb": round(sum(p["anon"] for p in pts) / len(pts) / MB),
            "cpu_pct_of_one_core": round((pts[-1]["cpu_usec"] - pts[0]["cpu_usec"]) / 1e4 / out["window_s"], 2)}
    for k in ("used_mb", "anon_mb", "cpu_pct_of_one_core"):
        out[k] = round(sum(v[k] for v in out["per_container"].values()), 2)
    json.dump(out, open(sys.argv[2], "w"), indent=1)
    print(json.dumps(out))


if __name__ == "__main__":
    main()
