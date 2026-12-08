#!/usr/bin/env python3
"""Turn one run's raw files (samples.jsonl, progress.jsonl, meta.json, disk.json, latency.json)
into a summary JSON, and print it.

  analyze.py RESULTS_DIR/SYSTEM-SET OUT.json

Memory, summed over all the system's containers at each 2 s sample:
  used   memory.current - inactive_file (what `docker stats` shows)
  anon   anonymous memory (the processes' own; Postgres' shared buffers are shmem, also listed)
Peak = the highest sum during the import (t0 .. all work done); idle = the mean over the
5 minutes from done+5 min to done+10 min (after the ML models' 5-minute idle timeout).
CPU-seconds = the growth of cpu.stat usage_usec over the window, all containers together.
"""
import json
import os
import sys


def load_jsonl(p):
    out = []
    if not os.path.exists(p):
        return out
    for line in open(p):
        try:
            out.append(json.loads(line))
        except ValueError:
            pass
    return out


def remark(progress, system, expected, no_ml):
    """Recompute each poll's milestones from its counts with progress.py's current rules."""
    os.environ["NO_ML"] = "1" if no_ml else ""
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
    import importlib
    import progress as pr
    importlib.reload(pr)
    marks = pr.pocket_marks if system == "pocket" else pr.immich_marks
    for r in progress:
        if "r" in r:
            r["m"] = marks(r["r"], expected)
    return progress


def milestones(progress, t0):
    """The time each milestone last became true (it is true at the end)."""
    out = {}
    rows = [r for r in progress if "m" in r]
    if not rows:
        return out
    for k in rows[-1]["m"]:
        if not rows[-1]["m"][k]:
            continue
        t = rows[-1]["t"]
        for r in reversed(rows):
            if not r["m"].get(k):
                break
            t = r["t"]
        out[k] = round(t - t0, 1)
    return out


def sums(samples, lo, hi):
    pts = []
    for s in samples:
        if lo <= s["t"] <= hi and s["c"]:
            c = s["c"]
            pts.append({"t": s["t"], "n": len(c),
                        "used": sum(v["cur"] - v.get("inactive_file", 0) for v in c.values()),
                        "anon": sum(v.get("anon", 0) for v in c.values()),
                        "shmem": sum(v.get("shmem", 0) for v in c.values()),
                        "swap": sum(v.get("swap", 0) for v in c.values()),
                        "cpu": sum(v["cpu_usec"] for v in c.values()),
                        "per": {k: v["cur"] - v.get("inactive_file", 0) for k, v in c.items()},
                        "peak_cg": sum(v.get("peak", 0) for v in c.values())})
    return pts


def cpu_seconds(samples, lo, hi):
    """Per container growth of usage_usec between the first and last sample in the window."""
    first, last = {}, {}
    for s in samples:
        if lo <= s["t"] <= hi:
            for k, v in s["c"].items():
                first.setdefault(k, v["cpu_usec"])
                last[k] = v["cpu_usec"]
    per = {k: round((last[k] - first[k]) / 1e6, 1) for k in last}
    return round(sum(per.values()), 1), per


MB = 1024 * 1024


def metadata_done(rows, system, expected, t0):
    """When every file was in the catalog with its metadata read (dates, places)."""
    for r in rows:
        c = r["r"]
        if system == "pocket":
            ok = c["watch_done"] + c["watch_err"] >= expected and c["status"].get("new", 0) == 0
        else:
            ok = c["assets"] >= expected and c["metadata"] >= c["assets"]
        if ok:
            return round(r["t"] - t0, 1)
    return None


def counts(c, system):
    if system == "pocket":
        return {"total": c["assets"], "photos": c["photos"], "thumbs": c["thumbs"],
                "embed": c["ml"].get("embed", 0), "faces": c["ml"].get("faces", 0)}
    return {"total": c["visible"], "photos": c["visible"], "thumbs": c["thumbs"], "embed": c["smart"], "faces": c["faces_done"]}


def rates(rows, system, t_from, t0):
    """Throughput from t_from (every file in the catalog) to the last poll, and the times a whole
    run would take at those rates (EXTRAPOLATED)."""
    win = [r for r in rows if r["t"] >= t_from]
    a, b = win[0], win[-1]
    mins = (b["t"] - a["t"]) / 60
    ca, cb = counts(a["r"], system), counts(b["r"], system)
    out = {"window_min": round(mins, 1), "at_end": cb, "elapsed_at_end_s": round(b["t"] - t0)}
    for k in ("thumbs", "embed", "faces"):
        out[f"{k}_per_min"] = round((cb[k] - ca[k]) / mins, 1) if mins > 0 else None
    def eta(k, total):
        rate = out[f"{k}_per_min"]
        left = max(0, total - cb[k])
        return round(b["t"] - t0 + left / rate * 60) if rate else None
    out["extrapolated_browsable_s"] = eta("thumbs", cb["total"])
    e, f = eta("embed", cb["photos"]), eta("faces", cb["photos"])
    out["extrapolated_ml_done_s"] = max(e, f) if e and f else None
    return out


def main():
    d, out = sys.argv[1], sys.argv[2]
    meta = json.load(open(os.path.join(d, "meta.json")))
    samples = load_jsonl(os.path.join(d, "samples.jsonl"))
    progress = remark(load_jsonl(os.path.join(d, "progress.jsonl")), meta["system"], meta["expected_files"],
                      meta.get("no_ml") == "1")
    t0 = meta["t0"]
    ms = milestones(progress, t0)
    rows = [r for r in progress if "r" in r]
    partial = "ml_done" not in ms and "processed" not in ms
    t_work = rows[-1]["t"] if partial and rows else t0 + max(ms.get("ml_done", 0), ms.get("processed", 0))
    t_done = meta.get("t_done", t_work)
    imp = sums(samples, t0, t_work)
    idle = sums(samples, t_done + 300, t_done + 600)
    base = sums(samples, t0 - 120, t0)
    res = {"system": meta["system"], "set": meta["set"], "meta": meta, "milestones_s": ms, "partial": partial}
    res["catalog_with_metadata_s"] = metadata_done(rows, meta["system"], meta["expected_files"], t0)
    if partial and "ingested" in ms:
        res["partial_window"] = rates(rows, meta["system"], t0 + ms["ingested"], t0)
    if imp:
        pk = max(imp, key=lambda p: p["used"])
        res["peak_ram_mb"] = round(pk["used"] / MB)
        res["peak_ram_at_s"] = round(pk["t"] - t0)
        res["peak_ram_per_container_mb"] = {k: round(v / MB) for k, v in pk["per"].items()}
        res["peak_anon_mb"] = round(max(p["anon"] for p in imp) / MB)
        res["peak_swap_mb"] = round(max(p["swap"] for p in imp) / MB)
        res["peak_cgroup_highwater_sum_mb"] = round(max(p["peak_cg"] for p in imp) / MB)
        per_max = {}
        for p in imp:
            for k, v in p["per"].items():
                per_max[k] = max(per_max.get(k, 0), v)
        res["max_ram_each_container_mb"] = {k: round(v / MB) for k, v in per_max.items()}
    res["cpu_s_import_total"], res["cpu_s_import_per_container"] = cpu_seconds(samples, t0, t_work)
    if "browsable" in ms:
        res["cpu_s_to_browsable"], _ = cpu_seconds(samples, t0, t0 + ms["browsable"])
    for name, pts, lo, hi in (("idle", idle, t_done + 300, t_done + 600), ("empty_stack", base, t0 - 120, t0)):
        if pts:
            res[f"{name}_ram_mb"] = round(sum(p["used"] for p in pts) / len(pts) / MB)
            res[f"{name}_anon_mb"] = round(sum(p["anon"] for p in pts) / len(pts) / MB)
            res[f"{name}_ram_per_container_mb"] = {k: round(sum(p["per"].get(k, 0) for p in pts) / len(pts) / MB) for k in pts[-1]["per"]}
            cpu, _ = cpu_seconds(samples, lo, hi)
            span = pts[-1]["t"] - pts[0]["t"]
            res[f"{name}_cpu_pct_of_one_core"] = round(100 * cpu / span, 2) if span > 0 else None
            res[f"{name}_window_s"] = round(span)
    for f in ("disk.json", "latency.json", "idle-clean.json"):
        p = os.path.join(d, f)
        if os.path.exists(p):
            res[f[:-5]] = json.load(open(p))
    if progress:
        last = [r for r in progress if "r" in r]
        if last:
            res["final_counts"] = last[-1]["r"]
    json.dump(res, open(out, "w"), indent=1)
    show = {k: v for k, v in res.items() if k not in ("latency", "meta", "final_counts")}
    print(json.dumps(show, indent=1))


if __name__ == "__main__":
    main()
