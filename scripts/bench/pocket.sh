#!/usr/bin/env bash
# Pocket Photos (native library) bench run on one set.
#
#   pocket.sh run SET        fresh stack, import SET through the watched folder, wait for browsable
#                            and ML done, 10 min idle, latency, disk; then stop the stack
#   pocket.sh latency SET    the latency run again on a stack that is up (pocket.sh up SET)
#   pocket.sh up SET | down SET
#   NO_ML=1 pocket.sh run SET   the same with smart search, faces and duplicates off and no add-on
#   VARIANT=w APP_MEM=2g NATIVE_THUMBNAIL_WORKERS=3 … pocket.sh run SET
#                            an extra run with more memory / workers (results in pocket-SET-w)
#   pocket.sh idle SET       idle again without the watched folder (its 10 s re-scan of the whole set
#                            is an import artefact): up, 10 min settle, 5 min sampled -> idle-clean.json
#   pocket.sh wipe SET       delete the run's data (keeps results)
#
# SET is s18 or s100. Results go to $RESULTS/pocket-SET/.
set -euo pipefail
source "$(dirname "$0")/common.sh"
cmd="${1:?usage: pocket.sh run|latency|up|down|wipe SET}" SET="${2:?set}"
VARIANT="${VARIANT:-}"
DATA="$BENCH_ROOT/native-$SET${VARIANT:+-$VARIANT}"
export BENCH_DATA="$DATA/data" BENCH_SRC="$(src_for "$SET")" ML_MODELS="$BENCH_ROOT/pocket-ml-models"
export POCKET_PORT POCKET_IMAGE POCKET_ML_IMAGE RENDER_GID
export APP_MEM="${APP_MEM:-512m}" NATIVE_METADATA_WORKERS="${NATIVE_METADATA_WORKERS:-}" NATIVE_THUMBNAIL_WORKERS="${NATIVE_THUMBNAIL_WORKERS:-}" NATIVE_VIDEO_WORKERS="${NATIVE_VIDEO_WORKERS:-}"
OUT="$RESULTS/pocket-$SET${VARIANT:+-$VARIANT}"
URL="http://127.0.0.1:$POCKET_PORT"
JAR="$OUT/cookies.txt"
compose() { env -u WATCH_DIR docker compose -f "$HERE/pocket.yml" "$@"; }

wait_app() {
  for _ in $(seq 1 120); do curl -fsS "$URL/healthz" >/dev/null 2>&1 && return 0; sleep 2; done
  log "the app didn't come up"; docker logs --tail 30 photosbench-pocket-app >&2; return 1
}
login() {
  curl -fsS -c "$JAR" -H 'Content-Type: application/json' -d "{\"email\":\"$BENCH_USER\",\"password\":\"$BENCH_PASS\"}" "$URL/api/v1/auth/login" >/dev/null
}
api() { local m="$1" p="$2"; shift 2; curl -fsS -b "$JAR" -X "$m" -H 'Content-Type: application/json' "$@" "$URL$p"; }
ml_health() { docker exec photosbench-pocket-ml python3 -c 'import urllib.request;print(urllib.request.urlopen("http://127.0.0.1:3003/health").read().decode())'; }
expected_files() {
  find "$BENCH_SRC" -type f \( -iname '*.jpg' -o -iname '*.jpeg' -o -iname '*.heic' -o -iname '*.png' -o -iname '*.gif' \
    -o -iname '*.webp' -o -iname '*.mov' -o -iname '*.mp4' -o -iname '*.m4v' \) -not -path '*/.*' | wc -l
}
export NO_ML="${NO_ML:-}"
sampler_start() {
  local c=(photosbench-pocket-app photosbench-pocket-ml); [[ "$NO_ML" == 1 ]] && c=(photosbench-pocket-app)
  python3 "$HERE/sample.py" "$OUT/samples.jsonl" 2 "${c[@]}" & echo $! >"$OUT/sampler.pid"
}
sampler_stop() { [[ -f "$OUT/sampler.pid" ]] && kill "$(cat "$OUT/sampler.pid")" 2>/dev/null; rm -f "$OUT/sampler.pid"; }

disk() {
  python3 - "$DATA/data" "$OUT/disk.json" "$ML_MODELS" <<'EOF'
import json, os, sys
root, out, models = sys.argv[1], sys.argv[2], sys.argv[3]
def du(p):
    t = 0
    for d, _, fs in os.walk(p):
        for f in fs:
            try: t += os.lstat(os.path.join(d, f)).st_blocks * 512
            except OSError: pass
    return t
lib = os.path.join(root, "library")
r = {"thumbs": du(os.path.join(lib, "thumbs")), "encoded_video": du(os.path.join(lib, "encoded")),
     "derived_other": du(os.path.join(lib, "derived")), "originals": du(os.path.join(lib, "originals")),
     "db": sum(os.lstat(os.path.join(root, f)).st_blocks * 512 for f in os.listdir(root) if f.startswith("pocket-photos.db")),
     "data_total": du(root), "ml_models": du(models)}
r["generated"] = r["thumbs"] + r["encoded_video"] + r["derived_other"] + r["db"]
json.dump(r, open(out, "w"), indent=1); print(r)
EOF
}

latency() {
  login
  local token months cities
  token=$(api POST /api/v1/tokens -d '{"name":"bench"}' | python3 -c 'import json,sys;v=json.load(sys.stdin);print(v.get("token") or v.get("plain") or v.get("secret"))')
  # the 5 biggest months with at most 1000 photos, and the 10 commonest places (shared with Immich's run)
  months=$(python3 - "$DATA/data/pocket-photos.db" <<'EOF'
import sqlite3, sys
c = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
rows = c.execute("SELECT substr(sort_at,1,7) m, COUNT(1) n FROM native_assets WHERE live_of IS NULL AND trashed_at IS NULL GROUP BY m HAVING n<=1000 ORDER BY n DESC LIMIT 5").fetchall()
print(",".join(r[0] for r in rows))
EOF
)
  cities=$(python3 - "$DATA/data/pocket-photos.db" <<'EOF'
import sqlite3, sys
c = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
rows = c.execute("SELECT city, COUNT(1) n FROM native_assets WHERE city<>'' AND live_of IS NULL GROUP BY city ORDER BY n DESC LIMIT 10").fetchall()
print(",".join(r[0] for r in rows))
EOF
)
  # the Immich run's months and places when it ran first (S100), so both answer the same questions
  [[ -s "$RESULTS/immich-$SET/months.txt" ]] && months=$(cat "$RESULTS/immich-$SET/months.txt")
  [[ -s "$RESULTS/immich-$SET/cities.txt" ]] && cities=$(cat "$RESULTS/immich-$SET/cities.txt")
  echo "$months" >"$OUT/months.txt"; echo "$cities" >"$OUT/cities.txt"
  log "latency: months $months; places $cities"
  python3 "$HERE/latency.py" pocket "$URL" "$OUT/latency.json" --token "$token" \
    --cookie "$(awk '$6=="pphotos_session"{print $7}' "$JAR")" --months "${MONTHS:-$months}" --cities "${CITIES:-$cities}" ${NO_ML:+--no-smart}
}

case "$cmd" in
  up) compose up -d; wait_app ;;
  down) sampler_stop || true; compose down ;;
  wipe) compose down 2>/dev/null || true; rm -rf "$DATA"; log "removed $DATA" ;;
  latency) latency ;;
  disk) disk ;;
  idle)
    if [[ "$NO_ML" == 1 ]]; then compose up -d app; else compose up -d; fi
    wait_app
    t1=$(date +%s)
    rm -f "$OUT/idle-clean.jsonl"
    c=(photosbench-pocket-app photosbench-pocket-ml); [[ "$NO_ML" == 1 ]] && c=(photosbench-pocket-app)
    timeout 900 python3 "$HERE/sample.py" "$OUT/idle-clean.jsonl" 2 "${c[@]}" || true
    python3 "$HERE/idle_summary.py" "$OUT/idle-clean.jsonl" "$OUT/idle-clean.json" "$t1"
    compose down ;;
  run)
    space_ok
    [[ -e "$DATA" ]] && { log "$DATA exists: wipe it first (pocket.sh wipe $SET)"; exit 1; }
    mkdir -p "$DATA/data" "$OUT"
    expected=$(expected_files); log "set $SET: $expected media files in $BENCH_SRC"
    # 1. the add-on first, so its models are fetched and loaded before the clock starts
    [[ "$NO_ML" == 1 ]] || compose up -d ml
    [[ "$NO_ML" == 1 ]] && st=ready && h='{"off": true}'
    [[ "$NO_ML" == 1 ]] || for i in $(seq 1 120); do
      h=$(ml_health 2>/dev/null || true)
      st=$(python3 -c 'import json,sys
try: f=json.loads(sys.argv[1])["features"]
except Exception: print("wait"); sys.exit()
s=[v.get("state") for v in f.values()]
print("failed" if "failed" in s else "ready" if all(x in ("ready","off") for x in s) else "wait")' "$h")
      [[ "$st" == ready ]] && break
      if [[ "$st" == failed ]]; then log "a model failed to load (a download): restarting the add-on"; compose restart ml; fi
      sleep 5
    done
    [[ "$st" == ready ]] || { log "the add-on isn't ready: $h"; exit 1; }
    log "add-on: $h"; echo "$h" >"$OUT/ml-health.json"
    # 2. the app without the watched folder: admin, OCR off
    compose up -d app; wait_app; login
    if [[ "$NO_ML" == 1 ]]; then sw=false; else sw=true; fi
    api PUT /api/v1/library/ml -d "{\"smart_search\":$sw,\"faces\":$sw,\"ocr\":false,\"duplicates\":$sw}" >/dev/null
    api GET /api/v1/library/ml >"$OUT/ml-settings.json"
    api GET /api/v1/library/status >"$OUT/status-before.json"
    # 3. idle baseline of the empty stack (2 min), then the import: the app again with WATCH_DIR
    sampler_start
    sleep 120
    t0=$(date +%s.%N)
    WATCH_DIR=/watch docker compose -f "$HERE/pocket.yml" up -d app
    wait_app
    python3 - "$OUT/meta.json" <<EOF
import json, sys
json.dump({"system": "pocket", "set": "$SET", "t0": $t0, "expected_files": $expected, "image": "$POCKET_IMAGE",
           "ml_image": "$POCKET_ML_IMAGE", "src": "$BENCH_SRC", "data": "$DATA", "app_mem": "$APP_MEM", "no_ml": "$NO_ML",
           "workers_env": {"metadata": "$NATIVE_METADATA_WORKERS", "thumbnail": "$NATIVE_THUMBNAIL_WORKERS", "video": "$NATIVE_VIDEO_WORKERS"}}, open(sys.argv[1], "w"), indent=1)
EOF
    log "import started; polling"
    python3 "$HERE/progress.py" pocket "$OUT/progress.jsonl" "$expected" "$DATA/data/pocket-photos.db" 10 "${LIMIT_S:-21600}" | tee "$OUT/milestones.txt" || true
    t_done=$(date +%s.%N)
    log "done; ${IDLE_S:-600} s idle"
    sleep "${IDLE_S:-600}"
    t_idle_end=$(date +%s.%N)
    login; api GET /api/v1/library/status >"$OUT/status-after.json"; api GET /api/v1/library/ml >"$OUT/ml-after.json"
    latency
    sampler_stop
    python3 - "$OUT/meta.json" <<EOF
import json, sys
m = json.load(open(sys.argv[1])); m.update({"t_done": $t_done, "t_idle_end": $t_idle_end}); json.dump(m, open(sys.argv[1], "w"), indent=1)
EOF
    docker logs photosbench-pocket-app >"$OUT/app.log" 2>&1 || true
    compose down
    disk
    log "finished: $OUT" ;;
  *) sed -n 2,11p "$0"; exit 2 ;;
esac
