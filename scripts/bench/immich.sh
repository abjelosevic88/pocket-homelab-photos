#!/usr/bin/env bash
# Immich bench run on one set, imported as an external library (Immich reads the files where they
# are; nothing is copied).
#
#   immich.sh run SET        fresh stack, import, wait for browsable and ML done, 10 min idle,
#                            latency, disk; then stop the stack
#   immich.sh latency SET    the latency run again on a stack that is up (immich.sh up SET)
#   immich.sh up SET | down SET
#   NO_ML=1 immich.sh run SET   the same with machine learning off (smart search, faces, duplicates)
#   immich.sh disk SET       disk use again (the stack must be up)
#   immich.sh idle SET       idle again after a restart: up, 10 min settle, 5 min sampled -> idle-clean.json
#   immich.sh wipe SET       delete the run's data (Postgres files belong to uid 999: removed from a container)
#
# Months and places for the latency run come from the Pocket run of the same set
# ($RESULTS/pocket-SET/months.txt, cities.txt) so both answer the same questions.
set -euo pipefail
source "$(dirname "$0")/common.sh"
cmd="${1:?usage: immich.sh run|latency|up|down|wipe SET}" SET="${2:?set}"
DATA="$BENCH_ROOT/immich-$SET"
export BENCH_DATA="$DATA" BENCH_SRC="$(src_for "$SET")" IMMICH_MODELS="$BENCH_ROOT/immich-models"
export IMMICH_PORT IMMICH_SERVER_IMAGE IMMICH_ML_IMAGE
OUT="$RESULTS/immich-$SET"
URL="http://127.0.0.1:$IMMICH_PORT"
ADMIN_EMAIL=bench@bench.local
CONTAINERS=(photosbench-immich-server photosbench-immich-ml photosbench-immich-db photosbench-immich-redis)
SERVICES=(immich-server immich-machine-learning redis database)
# NO_ML=1: machine learning switched off (Immich's setting) and its container not started
if [[ "${NO_ML:-}" == 1 ]]; then CONTAINERS=(photosbench-immich-server photosbench-immich-db photosbench-immich-redis); SERVICES=(immich-server redis database); fi
export NO_ML
compose() { docker compose -f "$HERE/immich.yml" "$@"; }
j() { python3 -c "import json,sys;v=json.load(sys.stdin);print($1)"; }
call() { local m="$1" p="$2"; shift 2; curl -fsS -X "$m" -H 'Content-Type: application/json' -H "x-api-key: $(cat "$OUT/apikey")" "$@" "$URL/api$p"; }
psql_() { docker exec photosbench-immich-db psql -U postgres -d immich -XAtc "$1"; }

wait_up() {
  for _ in $(seq 1 180); do curl -fsS "$URL/api/server/ping" >/dev/null 2>&1 && return 0; sleep 2; done
  log "Immich didn't come up"; docker logs --tail 40 photosbench-immich-server >&2; return 1
}
models() { # the CLIP ViT-B/32 (as Pocket and the live Immich) and buffalo_l, from the test stack's cache (read-only)
  [[ -d "$IMMICH_MODELS/clip/ViT-B-32__openai" && -d "$IMMICH_MODELS/facial-recognition/buffalo_l" ]] && return 0
  docker run --rm -v pocket-photos-immichtest-models:/m:ro -v "$IMMICH_MODELS:/out" alpine sh -c \
    'mkdir -p /out/clip /out/facial-recognition && cp -a /m/clip/ViT-B-32__openai /out/clip/ && cp -a /m/facial-recognition/buffalo_l /out/facial-recognition/'
}
expected_files() {
  find "$BENCH_SRC" -type f \( -iname '*.jpg' -o -iname '*.jpeg' -o -iname '*.heic' -o -iname '*.png' -o -iname '*.gif' \
    -o -iname '*.webp' -o -iname '*.mov' -o -iname '*.mp4' -o -iname '*.m4v' \) -not -path '*/.*' | wc -l
}
sampler_start() { python3 "$HERE/sample.py" "$OUT/samples.jsonl" 2 "${CONTAINERS[@]}" & echo $! >"$OUT/sampler.pid"; }
sampler_stop() { [[ -f "$OUT/sampler.pid" ]] && kill "$(cat "$OUT/sampler.pid")" 2>/dev/null; rm -f "$OUT/sampler.pid"; }

disk() { # while Postgres still runs: its database size; the folders from a container (uid 999 owns Postgres' files)
  local pg; pg=$(psql_ "SELECT pg_database_size('immich')")
  docker run --rm -v "$DATA:/d:ro" alpine sh -c 'for p in upload/thumbs upload/encoded-video upload/library upload/upload upload/profile upload/backups postgres; do printf "%s %s\n" "$p" "$(du -sk /d/$p 2>/dev/null | cut -f1)"; done' >"$OUT/du.txt"
  python3 - "$OUT/du.txt" "$OUT/disk.json" "$pg" "$IMMICH_MODELS" <<'EOF'
import json, os, sys
du = {}
for line in open(sys.argv[1]):
    p, _, k = line.strip().partition(" ")
    du[p] = int(k or 0) * 1024
def walk(p):
    t = 0
    for d, _, fs in os.walk(p):
        for f in fs:
            try: t += os.lstat(os.path.join(d, f)).st_blocks * 512
            except OSError: pass
    return t
r = {"thumbs": du.get("upload/thumbs", 0), "encoded_video": du.get("upload/encoded-video", 0),
     "postgres_dir": du.get("postgres", 0), "postgres_db_size": int(sys.argv[3]),
     "upload_other": sum(v for k, v in du.items() if k.startswith("upload/") and k not in ("upload/thumbs", "upload/encoded-video")),
     "ml_models": walk(sys.argv[4])}
r["generated"] = r["thumbs"] + r["encoded_video"] + r["postgres_dir"]
json.dump(r, open(sys.argv[2], "w"), indent=1); print(r)
EOF
}

latency() {
  local tok
  tok=$(curl -fsS -H 'Content-Type: application/json' -d "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$BENCH_PASS\"}" "$URL/api/auth/login" | j 'v["accessToken"]')
  local months cities
  # the Pocket run's months and places when it ran first; else Immich's own (5 biggest months of at
  # most 1000, 10 commonest places), which the later Pocket run then takes
  months="${MONTHS:-$(cat "$RESULTS/pocket-$SET/months.txt" 2>/dev/null || true)}"
  cities="${CITIES:-$(cat "$RESULTS/pocket-$SET/cities.txt" 2>/dev/null || true)}"
  [[ -n "$months" ]] || months=$(psql_ "SELECT string_agg(m, ',') FROM (SELECT to_char(\"localDateTime\", 'YYYY-MM') m, COUNT(1) n FROM asset
    WHERE \"deletedAt\" IS NULL AND visibility = 'timeline' GROUP BY 1 HAVING COUNT(1) <= 1000 ORDER BY n DESC LIMIT 5) t")
  [[ -n "$cities" ]] || cities=$(psql_ "SELECT string_agg(city, ',') FROM (SELECT e.city, COUNT(1) n FROM asset_exif e JOIN asset a ON a.id = e.\"assetId\"
    WHERE e.city IS NOT NULL AND a.visibility = 'timeline' GROUP BY 1 ORDER BY n DESC LIMIT 10) t")
  echo "$months" >"$OUT/months.txt"; echo "$cities" >"$OUT/cities.txt"
  call GET /search/cities >"$OUT/cities-immich.json" || true
  log "latency: months $months; places $cities"
  python3 "$HERE/latency.py" immich "$URL" "$OUT/latency.json" --key "$(cat "$OUT/apikey")" --bearer "$tok" --months "$months" --cities "$cities" ${NO_ML:+--no-smart}
}

case "$cmd" in
  up) models; compose up -d "${SERVICES[@]}"; wait_up ;;
  down) sampler_stop || true; compose down ;;
  wipe)
    compose down 2>/dev/null || true
    [[ -d "$DATA" ]] && docker run --rm -v "$BENCH_ROOT:/b" alpine rm -rf "/b/immich-$SET"
    log "removed $DATA" ;;
  latency) latency ;;
  disk) disk ;;
  idle)
    compose up -d "${SERVICES[@]}"; wait_up
    t1=$(date +%s)
    rm -f "$OUT/idle-clean.jsonl"
    timeout 900 python3 "$HERE/sample.py" "$OUT/idle-clean.jsonl" 2 "${CONTAINERS[@]}" || true
    python3 "$HERE/idle_summary.py" "$OUT/idle-clean.jsonl" "$OUT/idle-clean.json" "$t1"
    compose down ;;
  run)
    space_ok
    [[ -e "$DATA" ]] && { log "$DATA exists: wipe it first (immich.sh wipe $SET)"; exit 1; }
    mkdir -p "$DATA/upload" "$DATA/postgres" "$OUT"
    expected=$(expected_files); log "set $SET: $expected media files in $BENCH_SRC"
    models
    compose up -d "${SERVICES[@]}"; wait_up
    # admin, API key, settings: the same CLIP model as Pocket (ViT-B/32), OCR off, the rest Immich's defaults
    curl -fsS -H 'Content-Type: application/json' -d "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$BENCH_PASS\",\"name\":\"Bench\"}" "$URL/api/auth/admin-sign-up" >/dev/null
    tok=$(curl -fsS -H 'Content-Type: application/json' -d "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$BENCH_PASS\"}" "$URL/api/auth/login" | j 'v["accessToken"]')
    curl -fsS -H 'Content-Type: application/json' -H "Authorization: Bearer $tok" -d '{"name":"bench","permissions":["all"]}' "$URL/api/api-keys" | j 'v["secret"]' >"$OUT/apikey"
    call GET /system-config | python3 -c '
import json, os, sys
c = json.load(sys.stdin)
c["machineLearning"]["clip"]["modelName"] = "ViT-B-32__openai"
if "ocr" in c["machineLearning"]: c["machineLearning"]["ocr"]["enabled"] = False
c["newVersionCheck"]["enabled"] = False
if os.environ.get("NO_ML") == "1": c["machineLearning"]["enabled"] = False
print(json.dumps(c))' >"$OUT/system-config.json"
    call PUT /system-config --data-binary @"$OUT/system-config.json" >/dev/null
    uid=$(call GET /users/me | j 'v["id"]')
    call GET /server/about >"$OUT/about.json" || true
    sampler_start
    sleep 120
    t0=$(date +%s.%N)
    lib=$(call POST /libraries -d "{\"ownerId\":\"$uid\",\"importPaths\":[\"/mnt/set\"],\"exclusionPatterns\":[\"**/@eaDir/**\",\"**/._*\"]}" | j 'v["id"]')
    call POST "/libraries/$lib/scan" >/dev/null
    python3 - "$OUT/meta.json" <<EOF
import json, sys
json.dump({"system": "immich", "set": "$SET", "t0": $t0, "expected_files": $expected, "server_image": "$IMMICH_SERVER_IMAGE",
           "ml_image": "$IMMICH_ML_IMAGE", "src": "$BENCH_SRC", "data": "$DATA", "library": "$lib"}, open(sys.argv[1], "w"), indent=1)
EOF
    log "import started (library $lib); polling"
    python3 "$HERE/progress.py" immich "$OUT/progress.jsonl" "$expected" "$URL" "$(cat "$OUT/apikey")" 10 "${LIMIT_S:-21600}" | tee "$OUT/milestones.txt" || true
    t_done=$(date +%s.%N)
    log "done; ${IDLE_S:-600} s idle"
    sleep "${IDLE_S:-600}"
    t_idle_end=$(date +%s.%N)
    call GET /server/statistics >"$OUT/statistics.json" || true
    call GET /jobs >"$OUT/jobs-after.json" || true
    latency
    sampler_stop
    python3 - "$OUT/meta.json" <<EOF
import json, sys
m = json.load(open(sys.argv[1])); m.update({"t_done": $t_done, "t_idle_end": $t_idle_end}); json.dump(m, open(sys.argv[1], "w"), indent=1)
EOF
    docker logs photosbench-immich-server >"$OUT/server.log" 2>&1 || true
    disk
    compose down
    log "finished: $OUT" ;;
  *) sed -n 2,13p "$0"; exit 2 ;;
esac
