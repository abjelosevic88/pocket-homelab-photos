#!/usr/bin/env bash
# Generate S100: 100,000 unique JPEGs cut from the real S18 photos (different crops, sizes
# 1600-3000 px, qualities), with EXIF dates spread over 2005-2025 and GPS around 40 cities
# (75 % of them). Deterministic for the same source list and seed.
#
#   gen-s100.sh [COUNT] [SEED] [JOBS]      (defaults 100000 100 10)
#   REPAIR_ONLY=1 gen-s100.sh              only make again the images the last run's log says failed
#
# Reads S18 read-only; writes $S100_SRC. Uses pocket-photos:local for vips and exiftool.
set -euo pipefail
source "$(dirname "$0")/common.sh"
COUNT="${1:-100000}" SEED="${2:-100}" JOBS="${3:-10}"
mkdir -p "$S100_SRC"
list="$BENCH_ROOT/s18-sources.txt" plan="$BENCH_ROOT/s100-plan.tsv"
(cd "$S18_SRC" && find . -type f \( -iname '*.jpg' -o -iname '*.jpeg' -o -iname '*.heic' \) | sed 's|^\./||' | LC_ALL=C sort) >"$list"
log "$(wc -l <"$list") JPEG/HEIC sources (sha256 $(sha256sum "$list" | cut -c1-16))"
python3 "$HERE/s100_plan.py" "$list" "$plan" "$COUNT" "$SEED"
space_ok || exit 1
start=$(date +%s)
[[ -n "${REPAIR_ONLY:-}" ]] || docker run --rm --name photosbench-gen-s100 --user 1000:1000 --entrypoint sh \
  -v "$S18_SRC:/src:ro" -v "$S100_SRC:/out" -v "$BENCH_ROOT/tmp:/work" -e TMPDIR=/work -v "$plan:/plan.tsv:ro" -v "$HERE/s100-worker.sh:/worker.sh:ro" \
  "$POCKET_IMAGE" -c "tr '\n' '\0' </plan.tsv | xargs -0 -n1 -P $JOBS sh /worker.sh" 2>"$BENCH_ROOT/s100-gen.log"
# vips now and then crashes on exit (after or before writing): the sources with a failed image are
# made again (the same crops: the plan is fixed), up to three times
for round in 1 2 3; do
  grep -oE '^FAIL [^ ]+' "$BENCH_ROOT/s100-gen.log" | cut -d' ' -f2 | sort -u >"$BENCH_ROOT/tmp/s100-failed.txt" || true
  [[ -s "$BENCH_ROOT/tmp/s100-failed.txt" ]] || break
  log "round $round: $(wc -l <"$BENCH_ROOT/tmp/s100-failed.txt") images to make again"
  grep -F -f "$BENCH_ROOT/tmp/s100-failed.txt" "$plan" >"$BENCH_ROOT/tmp/s100-redo.tsv"
  mv "$BENCH_ROOT/s100-gen.log" "$BENCH_ROOT/s100-gen.$round.log"
  docker run --rm --name photosbench-gen-s100 --user 1000:1000 --entrypoint sh \
    -v "$S18_SRC:/src:ro" -v "$S100_SRC:/out" -v "$BENCH_ROOT/tmp:/work" -e TMPDIR=/work -v "$BENCH_ROOT/tmp/s100-redo.tsv:/plan.tsv:ro" -v "$HERE/s100-worker.sh:/worker.sh:ro" \
    "$POCKET_IMAGE" -c "tr '\n' '\0' </plan.tsv | xargs -0 -n1 -P $JOBS sh /worker.sh" 2>"$BENCH_ROOT/s100-gen.log"
done
log "done in $(( $(date +%s) - start )) s: $(find "$S100_SRC" -name '*.jpg' | wc -l) files, $(du -sh "$S100_SRC" | cut -f1)"
grep -c '^SKIP\|^FAIL' "$BENCH_ROOT/s100-gen.log" || true
