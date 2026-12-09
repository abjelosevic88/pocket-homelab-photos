#!/usr/bin/env python3
"""Markdown tables for docs/benchmark.md from the summaries analyze.py wrote.

  table.py docs/benchmark-raw SET [SET...]
"""
import json
import os
import sys

GB = 1024 ** 3


def hms(s):
    if s is None:
        return "–"
    s = int(round(s))
    h, m = divmod(s // 60, 60)
    return f"{h} h {m:02d} min" if h else f"{m} min {s % 60:02d} s"


def gb(b):
    return "–" if b is None else (f"{b / GB:.2f} GiB" if b >= GB / 10 else f"{b / 1024 ** 2:.0f} MiB")


def lat(r, q, auth):
    try:
        v = r["latency"]["auth"][auth][q]
        return f"{v['p50_ms']:.1f} / {v['p95_ms']:.1f}"
    except (KeyError, TypeError):
        return "–"


def main():
    d, sets = sys.argv[1], sys.argv[2:]
    for st in sets:
        runs = {}
        for sysname in ("pocket", "immich"):
            p = os.path.join(d, f"{sysname}-{st}.json")
            if os.path.exists(p):
                runs[sysname] = json.load(open(p))
        if not runs:
            continue
        P, I = runs.get("pocket", {}), runs.get("immich", {})
        rows = [
            ("Idle RAM, all containers (docker stats \"used\")", lambda r: f"{r.get('idle_ram_mb', '–')} MB"),
            ("Idle RAM, anonymous only", lambda r: f"{r.get('idle_anon_mb', '–')} MB"),
            ("Idle CPU (% of one core)", lambda r: f"{r.get('idle_cpu_pct_of_one_core', '–')} %"),
            ("Idle RAM after a restart (\"used\" / anonymous)", lambda r: f"{r.get('idle-clean', {}).get('used_mb', '–')} / {r.get('idle-clean', {}).get('anon_mb', '–')} MB"),
            ("Idle CPU after a restart", lambda r: f"{r.get('idle-clean', {}).get('cpu_pct_of_one_core', '–')} %"),
            ("Peak RAM during import (sum, \"used\")", lambda r: f"{r.get('peak_ram_mb', '–')} MB"),
            ("Peak RAM, anonymous only", lambda r: f"{r.get('peak_anon_mb', '–')} MB"),
            ("Peak swap in use", lambda r: f"{r.get('peak_swap_mb', '–')} MB"),
            ("CPU-seconds, whole import", lambda r: f"{r.get('cpu_s_import_total', 0):,.0f}"),
            ("CPU-seconds to browsable", lambda r: f"{r.get('cpu_s_to_browsable', 0):,.0f}"),
            ("Generated files on disk", lambda r: gb(r.get("disk", {}).get("generated"))),
            ("— thumbnails/previews", lambda r: gb(r.get("disk", {}).get("thumbs"))),
            ("— encoded videos", lambda r: gb(r.get("disk", {}).get("encoded_video"))),
            ("— database", lambda r: gb(r.get("disk", {}).get("db", r.get("disk", {}).get("postgres_dir")))),
            ("Originals copied", lambda r: gb(r.get("disk", {}).get("originals")) if r.get("system") == "pocket" else "no (external library)"),
            ("ML model cache (separate)", lambda r: gb(r.get("disk", {}).get("ml_models"))),
            ("Import → every file in the catalog", lambda r: hms(r.get("milestones_s", {}).get("ingested"))),
            ("Import → browsable (all thumbnails)", lambda r: hms(r.get("milestones_s", {}).get("browsable"))),
            ("Import → videos encoded too", lambda r: hms(r.get("milestones_s", {}).get("processed"))),
            ("Import → ML done (smart search + faces)", lambda r: hms(r.get("milestones_s", {}).get("ml_done"))),
        ]
        print(f"\n### {st.upper()}\n")
        print("| | Pocket (native) | Immich |\n| --- | --- | --- |")
        for name, f in rows:
            print(f"| {name} | {f(P) if P else '–'} | {f(I) if I else '–'} |")
        print("\nLatency, warm, p50 / p95 in ms (API token on Pocket, API key on Immich; 200 requests each):\n")
        print("| Question | Pocket | Immich |\n| --- | --- | --- |")
        for q, label in (("buckets", "Timeline months"), ("month", "One month's photos"), ("month_search", "One month, as a search (Immich)"),
                         ("page120", "First screen of a month (120)"), ("city", "Place search (text)"), ("city_filter", "Place filter (Pocket)"),
                         ("smart", "Smart search (100 best)")):
            print(f"| {label} | {lat(P, q, 'api_token')} | {lat(I, q, 'api_key')} |")
        print("\nWith a browser session instead (cookie on Pocket, bearer on Immich):\n")
        print("| Question | Pocket | Immich |\n| --- | --- | --- |")
        for q in ("buckets", "month", "month_search", "page120", "city", "city_filter", "smart"):
            print(f"| {q} | {lat(P, q, 'session_cookie')} | {lat(I, q, 'session_bearer')} |")


if __name__ == "__main__":
    main()
