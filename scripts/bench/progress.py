#!/usr/bin/env python3
"""Poll a bench stack's catalog every INTERVAL seconds and note when it is browsable and when
its ML is done. Writes one JSON line per poll and prints milestones; exits once ML is done
(or at the time limit).

  progress.py pocket OUT.jsonl EXPECTED DB_PATH [INTERVAL] [LIMIT_S]
  progress.py immich OUT.jsonl EXPECTED API_URL API_KEY [INTERVAL] [LIMIT_S]

EXPECTED is the number of media files in the set.

Pocket (its SQLite, read-only):
  ingested   every file of the set is in watch_files with an asset
  browsable  ingested, no metadata/thumbnail job left (queued or running), every asset has its
             thumbnail (or failed)
  processed  browsable and no video job left
  ml_done    processed-or-not, every photo has smart search and faces read (native_ml), no
             embed/faces/duplicates job left
Immich (its Postgres through docker exec, and GET /api/jobs):
  ingested   library scan queue empty and EXPECTED assets in the catalog
  browsable  ingested, metadata/thumbnail queues empty, every visible asset has a thumbnail file
             (the hidden video half of a Live Photo gets none in Immich)
  processed  browsable and the video conversion queue empty
  ml_done    smart search, face detection, facial recognition, duplicate queues empty and every
             asset has its smart search vector and face detection done
A milestone counts once it has held for STABLE seconds (the ML catch-ups re-queue now and then).

PARTIAL_S=N (environment): a partial run (S100). Once every file is in the catalog, poll N seconds
more, then exit; the full times are extrapolated from the rates in that window (analyze.py).
"""
import json
import os
import sqlite3
import subprocess
import sys
import time
import urllib.request

STABLE = 60
NO_ML = os.environ.get("NO_ML") == "1"  # ML switched off for this run: "ML done" is not waited for


def pocket_poll(db):
    con = sqlite3.connect(f"file:{db}?mode=ro", uri=True, timeout=30)
    q = lambda s: con.execute(s).fetchall()
    try:
        r = {}
        r["assets"] = q("SELECT COUNT(1) FROM native_assets WHERE trashed_at IS NULL")[0][0]
        r["photos"] = q("SELECT COUNT(1) FROM native_assets WHERE live_of IS NULL AND trashed_at IS NULL AND status<>'new'")[0][0]
        r["status"] = dict(q("SELECT status, COUNT(1) FROM native_assets GROUP BY status"))
        r["thumbs"] = q("SELECT COUNT(1) FROM native_assets WHERE thumb_at<>''")[0][0]
        r["no_thumb_ok"] = q("SELECT COUNT(1) FROM native_assets WHERE thumb_at='' AND status<>'failed'")[0][0]
        r["videos_encoded"] = q("SELECT COUNT(1) FROM native_assets WHERE encoded<>''")[0][0]
        r["jobs"] = {f"{k}:{s}": n for k, s, n in q("SELECT kind, state, COUNT(1) FROM native_jobs GROUP BY kind, state")}
        r["ml"] = dict(q("SELECT kind, COUNT(1) FROM native_ml GROUP BY kind"))
        r["faces"] = q("SELECT COUNT(1) FROM native_faces")[0][0]
        r["people"] = q("SELECT COUNT(1) FROM native_people")[0][0]
        r["watch_done"] = q("SELECT COUNT(1) FROM watch_files WHERE asset_id<>''")[0][0]
        r["watch_err"] = q("SELECT COUNT(1) FROM watch_files WHERE asset_id='' AND error<>''")[0][0]
    finally:
        con.close()
    return r


def pocket_marks(r, expected):
    left = lambda *kinds: sum(n for k, n in r["jobs"].items() if k.split(":")[0] in kinds and not k.endswith(":failed"))
    ingested = r["watch_done"] + r["watch_err"] >= expected
    browsable = ingested and left("metadata", "thumbnail") == 0 and r["no_thumb_ok"] == 0
    processed = browsable and left("video") == 0
    ml_done = browsable if NO_ML else (browsable and left("embed", "faces", "duplicates") == 0
               and r["ml"].get("embed", 0) >= r["photos"] and r["ml"].get("faces", 0) >= r["photos"])
    return {"ingested": ingested, "browsable": browsable, "processed": processed, "ml_done": ml_done}


def psql(sql):
    out = subprocess.run(["docker", "exec", "photosbench-immich-db", "psql", "-U", "postgres", "-d", "immich", "-XAtc", sql],
                         capture_output=True, text=True, timeout=120)
    if out.returncode:
        raise RuntimeError(out.stderr.strip())
    return out.stdout.strip()


def immich_poll(url, key):
    req = urllib.request.Request(url + "/api/jobs", headers={"x-api-key": key})
    jobs = json.load(urllib.request.urlopen(req, timeout=30))
    r = {"queues": {k: {"active": v["jobCounts"]["active"], "waiting": v["jobCounts"]["waiting"] + v["jobCounts"].get("delayed", 0),
                        "failed": v["jobCounts"]["failed"]} for k, v in jobs.items()}}
    row = psql("""SELECT
      (SELECT COUNT(1) FROM asset WHERE "deletedAt" IS NULL),
      (SELECT COUNT(1) FROM asset WHERE "deletedAt" IS NULL AND visibility <> 'hidden'),
      (SELECT COUNT(DISTINCT "assetId") FROM asset_file WHERE type = 'thumbnail'),
      (SELECT COUNT(1) FROM asset_job_status WHERE "metadataExtractedAt" IS NOT NULL),
      (SELECT COUNT(1) FROM smart_search),
      (SELECT COUNT(1) FROM asset_job_status WHERE "facesRecognizedAt" IS NOT NULL),
      (SELECT COUNT(1) FROM asset_face),
      (SELECT COUNT(1) FROM person),
      (SELECT COUNT(DISTINCT "assetId") FROM asset_file WHERE type = 'encoded_video')""").split("|")
    keys = ["assets", "visible", "thumbs", "metadata", "smart", "faces_done", "faces", "people", "videos_encoded"]
    r.update({k: int(v) for k, v in zip(keys, row)})
    return r


def immich_marks(r, expected):
    busy = lambda *names: sum(r["queues"].get(n, {}).get("active", 0) + r["queues"].get(n, {}).get("waiting", 0) for n in names)
    ingested = busy("library") == 0 and r["assets"] >= expected
    browsable = ingested and busy("metadataExtraction", "thumbnailGeneration", "sidecar") == 0 and r["thumbs"] >= r["visible"]
    processed = browsable and busy("videoConversion") == 0
    ml_done = browsable if NO_ML else (browsable and busy("smartSearch", "faceDetection", "facialRecognition", "duplicateDetection") == 0
               and r["smart"] >= r["visible"] and r["faces_done"] >= r["visible"])
    return {"ingested": ingested, "browsable": browsable, "processed": processed, "ml_done": ml_done}


def main():
    kind, out, expected = sys.argv[1], sys.argv[2], int(sys.argv[3])
    if kind == "pocket":
        db = sys.argv[4]
        rest = sys.argv[5:]
        poll, marks = (lambda: pocket_poll(db)), pocket_marks
    else:
        url, key = sys.argv[4], sys.argv[5]
        rest = sys.argv[6:]
        poll, marks = (lambda: immich_poll(url, key)), immich_marks
    interval = float(rest[0]) if rest else 10
    limit = float(rest[1]) if len(rest) > 1 else 6 * 3600
    t0 = time.time()
    since, reached = {}, {}
    with open(out, "a", buffering=1) as f:
        while True:
            t = time.time()
            try:
                r = poll()
                m = marks(r, expected)
            except Exception as e:  # a busy database: try again next round
                f.write(json.dumps({"t": round(t, 3), "error": str(e)[:300]}) + "\n")
                time.sleep(interval)
                continue
            for k, ok in m.items():
                if ok:
                    since.setdefault(k, t)
                    if k not in reached and t - since[k] >= STABLE:
                        reached[k] = since[k]
                        print(f"[{time.strftime('%H:%M:%S')}] {k} at +{since[k] - t0:.0f} s (since start of polling)", flush=True)
                else:
                    since.pop(k, None)
            f.write(json.dumps({"t": round(t, 3), "r": r, "m": m}) + "\n")
            partial = float(os.environ.get("PARTIAL_S") or 0)
            if partial and "ingested" in reached and t - reached["ingested"] >= partial:
                print(f"[{time.strftime('%H:%M:%S')}] partial run: {partial:.0f} s after ingest, stopping here", flush=True)
                return
            if "ml_done" in reached and ("processed" in reached or os.environ.get("SKIP_VIDEO") == "1"):
                return
            if t - t0 > limit:
                print("time limit reached", flush=True)
                return
            time.sleep(max(0.0, interval - (time.time() - t)))


if __name__ == "__main__":
    main()
