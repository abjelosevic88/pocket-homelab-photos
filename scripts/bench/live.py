#!/usr/bin/env python3
"""An extra data point: the live containers' memory and CPU, read-only from cgroup v2 (nothing
is changed in them). Samples every 2 s for SECONDS and writes the means.

  live.py OUT_DIR [SECONDS]
"""
import json
import os
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
NAMES = ["pocket-photos", "immich_server", "immich_machine_learning", "immich_postgres", "immich_redis"]
MB = 1 << 20


def main():
    out = sys.argv[1]
    secs = int(sys.argv[2]) if len(sys.argv) > 2 else 300
    os.makedirs(out, exist_ok=True)
    raw = os.path.join(out, "samples.jsonl")
    subprocess.run(["timeout", str(secs), sys.executable, os.path.join(HERE, "sample.py"), raw, "2", *NAMES])
    rows = [json.loads(l) for l in open(raw)]
    res = {}
    for n in NAMES:
        pts = [r["c"][n] for r in rows if n in r["c"]]
        if not pts:
            continue
        ts = [r["t"] for r in rows if n in r["c"]]
        res[n] = {"used_mb": round(sum(p["cur"] - p.get("inactive_file", 0) for p in pts) / len(pts) / MB),
                  "anon_mb": round(sum(p["anon"] for p in pts) / len(pts) / MB),
                  "swap_mb": round(sum(p.get("swap", 0) for p in pts) / len(pts) / MB),
                  "cpu_pct_of_one_core": round((pts[-1]["cpu_usec"] - pts[0]["cpu_usec"]) / 1e4 / (ts[-1] - ts[0]), 2)}
    res["immich_total_used_mb"] = sum(v["used_mb"] for k, v in res.items() if k.startswith("immich"))
    res["window_s"] = round(rows[-1]["t"] - rows[0]["t"])
    json.dump(res, open(os.path.join(out, "summary.json"), "w"), indent=1)
    print(json.dumps(res, indent=1))


if __name__ == "__main__":
    main()
