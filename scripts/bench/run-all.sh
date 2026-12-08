#!/usr/bin/env bash
# The whole bench in order, one system at a time, each step's summary written by analyze.py.
# Waits first for a run already going (pocket-s18). Steps whose results exist are skipped.
#
#   run-all.sh            (run it detached: setsid nohup scripts/bench/run-all.sh >log 2>&1 &)
#
# Order and settings (2026-12-08 plan):
#   pocket s18      as deployed: app 512 MB (1 metadata, 1 picture, 1 video worker), ML add-on on the iGPU
#   immich s18      no limits, ML on the iGPU
#   immich s100     partial (PARTIAL_S=3600): catalog filled, 60 min of processing, latency, stop
#   pocket s100     partial, app 2 GB with Immich's default job concurrency (5 metadata, 3 thumbnail, 1 video)
#   pocket s18 (w)  if there is time: app 2 GB, same workers as above, ML on; not waiting for the
#                   video queue (SKIP_VIDEO=1): browsable and ML done are what it is for
set -uo pipefail
source "$(dirname "$0")/common.sh"
RAW="${RAW:-$HERE/../../docs/benchmark-raw}"
mkdir -p "$RAW"
summarize() { python3 "$HERE/analyze.py" "$RESULTS/$1" "$RAW/$1.json" >/dev/null && log "summary: $RAW/$1.json"; }
running() { pgrep -f "pocket.sh run|immich.sh run" >/dev/null; }

while running; do sleep 60; done
[[ -f "$RESULTS/pocket-s18/disk.json" ]] && { "$HERE/pocket.sh" disk s18 >/dev/null; summarize pocket-s18; }

step() { # NAME CMD...
  local name="$1"; shift
  if [[ -f "$RAW/$name.json" ]]; then log "$name: done before"; return 0; fi
  space_ok || { log "stopping: low space"; exit 1; }
  log "$name: start"
  "$@" >"$RESULTS/$name.out" 2>&1
  log "$name: exit $?"
  summarize "$name"
}

step immich-s18 env LIMIT_S=36000 "$HERE/immich.sh" run s18
# S100 is a partial run on both: every file into the catalog, then 60 min of processing, the
# latency set at 100k, stop; full times are extrapolated from the rates (analyze.py)
step immich-s100 env PARTIAL_S=3600 IDLE_S=0 LIMIT_S=21600 "$HERE/immich.sh" run s100
step pocket-s100-w env PARTIAL_S=3600 IDLE_S=0 VARIANT=w APP_MEM=2g NATIVE_METADATA_WORKERS=5 NATIVE_THUMBNAIL_WORKERS=3 NATIVE_VIDEO_WORKERS=1 LIMIT_S=21600 "$HERE/pocket.sh" run s100
if [[ "$(date +%H)" -lt 9 || -n "${FORCE_W:-}" ]]; then
  step pocket-s18-w env SKIP_VIDEO=1 VARIANT=w APP_MEM=2g NATIVE_METADATA_WORKERS=5 NATIVE_THUMBNAIL_WORKERS=3 NATIVE_VIDEO_WORKERS=1 LIMIT_S=21600 "$HERE/pocket.sh" run s18
else
  log "pocket-s18-w: skipped, not enough time left"
fi
log "all done"
