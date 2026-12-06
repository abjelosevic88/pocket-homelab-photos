#!/usr/bin/env bash
# Rehearses docs/immich-rollback.md on a throwaway install (the live test stack):
#
#   1. a library filled at FROM (the contract run: two people, photos, a video, albums, links…)
#   2. a matched backup: Immich stopped, database dump + media archive + the exact images
#   3. an upgrade to TO (Immich migrates the database forward), then a photo uploaded after the backup
#   4. immich-pin-guard must refuse to start FROM's images on the migrated database
#   5. the rollback: database and media restored as a pair, FROM's images started
#   6. checks: Immich answers as FROM, the library is exactly as backed up (counts, every field
#      Pocket reads, the post-backup photo gone, media files identical), Pocket Photos' own code works
#
#   rehearse-rollback.sh [FROM_SERVER FROM_ML TO_SERVER TO_ML]   (default 3.4.1 -> the pin)
# Writes a short report to $STATE_DIR/rehearsal-<date>.md. Exit 0 = the rollback worked.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=run.sh
. "$HERE/run.sh"

FROM_SERVER="${1:-ghcr.io/immich-app/immich-server:v3.4.1@sha256:7c489add298fc2f92cda4c777de6462aa206877e04087b815f62c7664af0b53b}"
FROM_ML="${2:-ghcr.io/immich-app/immich-machine-learning:v3.4.1@sha256:8adebf414256f6e4f837bfbb66fa94f14f4da7260e3a1d65cbba49e4e35d8764}"
TO_SERVER="${3:-$(pin server)}"
TO_ML="${4:-$(pin machine_learning)}"
FROM_V=$(tag_version "$FROM_SERVER"); TO_V=$(tag_version "$TO_SERVER")
DB="$PROJECT-db"
BK="$STATE_DIR/rehearsal-backup"
REPORT="$STATE_DIR/rehearsal-$(date +%Y%m%d-%H%M).md"
STATE="$STATE_DIR/contract-state.json"
mkdir -p "$BK"
exec 9>"$STATE_DIR/.lock"; flock -n 9 || { log "another live test is running"; exit 75; }
step() { log "== $*"; echo "- $*" >>"$REPORT"; }
die() { log "REHEARSAL FAILED: $*"; echo "- **FAILED: $***" >>"$REPORT"; exit 1; }
sql() { docker exec "$DB" psql -U postgres -d immich -XAtc "$1"; }
media_list() { docker run --rm -v "${PROJECT}_photos:/data:ro" --entrypoint sh "$(pin database)" -c 'cd /data && find . -type f -path "./upload/*" ! -name .immich -exec sha256sum {} + | sort'; } # .immich: Immich's folder marker, rewritten on every start
api() { curl -fsS -H "x-api-key: $(jq -r .vars.keyA "$STATE")" "http://127.0.0.1:$PORT/api$1" "${@:2}"; }

echo "# Immich rollback rehearsal $(date '+%F %H:%M') ($FROM_V -> $TO_V -> $FROM_V)" >"$REPORT"
down; trap down EXIT

step "library filled at Immich $FROM_V"
up "$FROM_SERVER" "$FROM_ML"
gotest ./internal/immichcontract '^TestLive$' IMMICH_CONTRACT_URL="http://127.0.0.1:$PORT" IMMICH_CONTRACT_STATE="$STATE" >"$BK/fill.log" 2>&1 || die "filling the library (see $BK/fill.log)"
before_assets=$(sql "SELECT count(*) FROM asset"); before_albums=$(sql "SELECT count(*) FROM album")
before_history=$(sql "SELECT string_agg(version, ',' ORDER BY \"createdAt\") FROM version_history")

step "matched backup: Immich stopped, database dump + media archive + images ($before_assets assets, $before_albums albums, history $before_history)"
compose stop immich-server immich-machine-learning >&2
docker exec "$DB" pg_dumpall --clean --if-exists -U postgres | gzip >"$BK/immich.sql.gz"
docker run --rm -v "${PROJECT}_photos:/data:ro" -v "$BK:/backup" --entrypoint tar "$(pin database)" czf /backup/media.tgz -C /data .
media_list >"$BK/media.sha256"
printf 'IMMICH_SERVER_IMAGE=%s\nIMMICH_ML_IMAGE=%s\n' "$FROM_SERVER" "$FROM_ML" >"$BK/images.env"
echo "  - dump $(du -h "$BK/immich.sql.gz" | cut -f1), media $(du -h "$BK/media.tgz" | cut -f1), $(wc -l <"$BK/media.sha256") original files" >>"$REPORT"

step "upgrade to Immich $TO_V"
SERVER_IMAGE="$TO_SERVER"; ML_IMAGE="$TO_ML"
compose up -d --quiet-pull immich-server immich-machine-learning >&2
wait_ready "$TO_V" || die "Immich $TO_V didn't start"
after_history=$(sql "SELECT string_agg(version, ',' ORDER BY \"createdAt\") FROM version_history")
echo "  - version history now $after_history" >>"$REPORT"
# a photo the library doesn't have yet (random bytes after the JPEG's end: a new checksum)
{ cat "$REPO/internal/immichcontract/testdata/media/portrait.jpg"; head -c 32 /dev/urandom; } >"$BK/after-backup.jpg"
answer=$(api /assets -F "assetData=@$BK/after-backup.jpg;filename=after-backup.jpg" -F fileCreatedAt=2025-01-01T10:00:00Z -F fileModifiedAt=2025-01-01T10:00:00Z)
newid=$(jq -r .id <<<"$answer")
[[ "$(jq -r .status <<<"$answer")" == created && -n "$newid" ]] || die "upload after the backup: $answer"
sleep 5
step "a photo uploaded after the backup ($newid); library now $(sql 'SELECT count(*) FROM asset') assets"

step "immich-pin-guard refuses Immich $FROM_V on the library migrated to $TO_V"
compose stop immich-server immich-machine-learning >&2
SERVER_IMAGE="$FROM_SERVER"; ML_IMAGE="$FROM_ML"
if compose up -d immich-server >/dev/null 2>&1; then
  die "compose started Immich $FROM_V on a $TO_V library"
fi
docker logs "$PROJECT-pin-guard" 2>&1 | grep -q REFUSED || die "the guard didn't say why"
echo "  - guard: $(docker logs "$PROJECT-pin-guard" 2>&1 | grep REFUSED | head -1)" >>"$REPORT"

step "rollback: database and media restored as a pair, Immich $FROM_V images"
compose stop immich-server immich-machine-learning >/dev/null 2>&1 || true
gunzip -c "$BK/immich.sql.gz" \
  | sed "s/SELECT pg_catalog.set_config('search_path', '', false);/SELECT pg_catalog.set_config('search_path', 'public, pg_catalog', true);/g" \
  | docker exec -i "$DB" psql -X -q -U postgres -d postgres >/dev/null 2>"$BK/restore.err" || true
grep -v 'current user cannot be dropped\|role "postgres" already exists' "$BK/restore.err" | grep -i error && die "database restore errors (see $BK/restore.err)"
docker run --rm -v "${PROJECT}_photos:/data" -v "$BK:/backup:ro" --entrypoint sh "$(pin database)" -c 'find /data -mindepth 1 -delete && tar xzf /backup/media.tgz -C /data'
# shellcheck disable=SC1091
. "$BK/images.env"; SERVER_IMAGE="$IMMICH_SERVER_IMAGE"; ML_IMAGE="$IMMICH_ML_IMAGE"
compose up -d immich-server immich-machine-learning >&2 || die "Immich $FROM_V didn't start after the restore"
wait_ready "$FROM_V" || die "Immich $FROM_V didn't answer after the restore"

step "checks after the rollback"
[[ "$(sql "SELECT string_agg(version, ',' ORDER BY \"createdAt\") FROM version_history")" == "$before_history" ]] || die "version history isn't the backup's"
[[ "$(sql 'SELECT count(*) FROM asset')" == "$before_assets" && "$(sql 'SELECT count(*) FROM album')" == "$before_albums" ]] || die "counts differ from the backup"
code=$(curl -s -o /dev/null -w '%{http_code}' -H "x-api-key: $(jq -r .vars.keyA "$STATE")" "http://127.0.0.1:$PORT/api/assets/$newid")
[[ "$code" == 400 || "$code" == 404 ]] || die "the photo uploaded after the backup is still there ($code)"
media_list >"$BK/media-after.sha256"
diff "$BK/media.sha256" "$BK/media-after.sha256" >"$BK/media.diff" || { cat "$BK/media.diff" >&2; die "media files differ from the backup (see $BK/media.diff)"; }
echo "  - Immich $FROM_V, history $before_history, $before_assets assets / $before_albums albums as backed up, post-backup photo gone, $(wc -l <"$BK/media.sha256") originals identical (sha256)" >>"$REPORT"
gotest ./internal/immichcontract '^TestLive$' IMMICH_CONTRACT_URL="http://127.0.0.1:$PORT" IMMICH_CONTRACT_STATE="$STATE" IMMICH_CONTRACT_RECHECK=1 >"$BK/recheck.log" 2>&1 || die "contract re-check after the restore (see $BK/recheck.log)"
echo "  - contract re-check of every read: passed" >>"$REPORT"
gotest ./internal/server '^TestLiveImmich' IMMICH_LIVE_URL="http://127.0.0.1:$PORT" IMMICH_CONTRACT_STATE="$STATE" IMMICH_LIVE_UPGRADED=1 >"$BK/pocket.log" 2>&1 || die "Pocket Photos' own code after the restore (see $BK/pocket.log)"
echo "  - Pocket Photos' own live test: passed" >>"$REPORT"
echo "" >>"$REPORT"; echo "**Rollback rehearsal passed.**" >>"$REPORT"
log "rehearsal passed; report: $REPORT"
cat "$REPORT"
