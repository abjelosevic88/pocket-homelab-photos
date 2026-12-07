#!/usr/bin/env bash
# Live Immich tests: a throwaway Immich from the shipped docker-compose.yml (same pins, same
# immich-pin-guard) on 127.0.0.1:$IMMICH_TEST_PORT, then the contract (internal/immichcontract)
# and Pocket Photos' own code (internal/server TestLiveImmich) against it.
#
#   run.sh contract [SERVER_IMAGE ML_IMAGE]   fresh Immich (default: the pin), full contract + Pocket's code
#   run.sh record                             the same at the pin, and re-record internal/immichcontract/testdata
#   run.sh upgrade FROM_SERVER FROM_ML TO_SERVER TO_ML
#                                             fill a library at FROM, upgrade it to TO the way an install
#                                             would (guard included), check everything is still there
#   run.sh move                               the library move rehearsal (two people, Immich → Pocket library
#                                             → Immich) in a container with the Pocket library's tools
#   run.sh up [SERVER_IMAGE ML_IMAGE] | down  start / remove the test stack (volumes included)
#
# Images are full references (repo:tag@sha256:…). Exit status 0 = passed. Needs docker, jq, go.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"
PIN="$REPO/internal/immichpin/pin.json"
PORT="${IMMICH_TEST_PORT:-18145}"
PROJECT=pocket-photos-immichtest
STATE_DIR="${IMMICH_TEST_STATE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/pocket-photos-immich}"
# one lock per machine: every run uses the same compose project and port
LOCK="${XDG_RUNTIME_DIR:-/tmp}/pocket-photos-immichtest.lock"
take_lock() { # the nightly holds it for its whole run and says so
  [[ "${IMMICH_TEST_LOCK_HELD:-}" == 1 ]] && return 0
  exec 9>"$LOCK"; flock -n 9 || { log "another live test is running"; exit 75; }
}
mkdir -p "$STATE_DIR"
export PATH="$HOME/.nix-profile/bin:/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin:$PATH"

log() { echo "[$(date +%H:%M:%S)] $*" >&2; }
pin() { jq -r ".$1" "$PIN"; }
tag_version() { local t="${1%@*}"; t="${t##*:}"; t="${t#v}"; echo "${t%%-*}"; }

SERVER_IMAGE="$(pin server)"
ML_IMAGE="$(pin machine_learning)"

# The shell's own variables must not leak into compose (a stray DB_PASSWORD or TZ would).
compose() {
  env -i HOME="$HOME" PATH="$PATH" IMMICH_TEST_PORT="$PORT" \
    IMMICH_SERVER_IMAGE="$SERVER_IMAGE" IMMICH_ML_IMAGE="$ML_IMAGE" \
    docker compose -p "$PROJECT" -f "$REPO/docker-compose.yml" -f "$HERE/test.override.yml" --profile immich "$@"
}

gotest() { # PKG RUN [ENV=VAL…]
  local pkg="$1" run="$2"; shift 2
  (cd "$REPO" && env -i HOME="$HOME" PATH="$PATH" GOTOOLCHAIN=local "$@" \
    go test "$pkg" -run "$run" -count=1 -v -timeout 60m)
}

down() {
  log "removing the test stack"
  compose down -v --remove-orphans >/dev/null 2>&1 || true
}

wait_ready() { # EXPECTED_VERSION
  local want="$1" deadline=$((SECONDS + 900)) v
  while ((SECONDS < deadline)); do
    if v=$(curl -fsS "http://127.0.0.1:$PORT/api/server/version" 2>/dev/null); then
      v=$(jq -r '"\(.major).\(.minor).\(.patch)"' <<<"$v")
      if [[ "$v" == "$want" ]]; then log "Immich $v is up"; return 0; fi
      log "Immich answers $v, waiting for $want"
    fi
    if [[ "$(docker inspect -f '{{.State.Status}} {{.State.ExitCode}}' "$PROJECT-pin-guard" 2>/dev/null)" == "exited 1" ]]; then
      log "immich-pin-guard refused to start Immich:"; docker logs "$PROJECT-pin-guard" 2>&1 | tail -5 >&2
      return 3
    fi
    sleep 5
  done
  log "Immich didn't come up as $want"; compose logs --tail 40 immich-server immich-pin-guard >&2 || true
  return 1
}

up() { # [SERVER ML]
  [[ $# -ge 2 ]] && { SERVER_IMAGE="$1"; ML_IMAGE="$2"; }
  docker volume create pocket-photos-immichtest-models >/dev/null
  log "starting Immich $(tag_version "$SERVER_IMAGE") (${SERVER_IMAGE##*/})"
  compose up -d --quiet-pull immich-server immich-machine-learning >&2 || return $?
  wait_ready "$(tag_version "$SERVER_IMAGE")"
}

contract_and_pocket() { # [record]
  local state="$STATE_DIR/contract-state.json" extra=()
  [[ "${1:-}" == record ]] && extra=(IMMICH_CONTRACT_RECORD="$REPO/internal/immichcontract/testdata" IMMICH_CONTRACT_VERSION="$(tag_version "$SERVER_IMAGE")")
  log "contract against Immich $(tag_version "$SERVER_IMAGE")"
  gotest ./internal/immichcontract '^TestLive$' IMMICH_CONTRACT_URL="http://127.0.0.1:$PORT" IMMICH_CONTRACT_STATE="$state" "${extra[@]}" || return 1
  log "Pocket Photos' own code against it"
  gotest ./internal/server '^TestLiveImmich' IMMICH_LIVE_URL="http://127.0.0.1:$PORT" IMMICH_CONTRACT_STATE="$state" || return 1
}

move_rehearsal() { # TestLiveImmichMove needs libvips/exiftool/ffmpeg: the same container as make test-native
  local state="$STATE_DIR/contract-state.json"
  gotest ./internal/immichcontract '^TestLive$' IMMICH_CONTRACT_URL="http://127.0.0.1:$PORT" IMMICH_CONTRACT_STATE="$state" || return 1
  log "moving a two-person library to the Pocket library and back"
  docker run --rm --network host -v "$REPO:/src" -v "$HOME/go/pkg/mod:/go/pkg/mod" -v "$STATE_DIR:/state" -w /src \
    -e IMMICH_LIVE_URL="http://127.0.0.1:$PORT" -e IMMICH_LIVE_MOVE=1 -e IMMICH_CONTRACT_STATE=/state/contract-state.json \
    golang:1.26-alpine sh -c 'apk add -q --no-cache vips-tools vips-heif exiftool libraw-tools ffmpeg x265 >/dev/null && mkdir -p web/dist &&
      go test ./internal/server/ -run "^TestLiveImmichMove$" -count=1 -v -timeout 60m'
}

# sourced (rehearse-rollback.sh): only the functions above
[[ "${BASH_SOURCE[0]}" != "$0" ]] && return 0

cmd="${1:-}"; shift || true
case "$cmd" in
  up) up "$@" ;;
  down) down ;;
  contract)
    take_lock
    down; trap down EXIT
    up "$@" && contract_and_pocket ;;
  move)
    take_lock
    down; trap down EXIT
    up && move_rehearsal ;;
  record)
    take_lock
    down; trap down EXIT
    up && contract_and_pocket record ;;
  upgrade)
    [[ $# -eq 4 ]] || { echo "usage: run.sh upgrade FROM_SERVER FROM_ML TO_SERVER TO_ML" >&2; exit 2; }
    take_lock
    down; trap down EXIT
    up "$1" "$2"
    state="$STATE_DIR/contract-state.json"
    log "filling a library at Immich $(tag_version "$1")"
    gotest ./internal/immichcontract '^TestLive$' IMMICH_CONTRACT_URL="http://127.0.0.1:$PORT" IMMICH_CONTRACT_STATE="$state"
    log "upgrading it to Immich $(tag_version "$3")"
    SERVER_IMAGE="$3"; ML_IMAGE="$4"
    compose up -d --quiet-pull immich-server immich-machine-learning >&2
    wait_ready "$(tag_version "$3")"
    log "is everything still there?"
    gotest ./internal/immichcontract '^TestLive$' IMMICH_CONTRACT_URL="http://127.0.0.1:$PORT" IMMICH_CONTRACT_STATE="$state" IMMICH_CONTRACT_RECHECK=1
    log "Pocket Photos' own code against the upgraded library"
    gotest ./internal/server '^TestLiveImmich' IMMICH_LIVE_URL="http://127.0.0.1:$PORT" IMMICH_CONTRACT_STATE="$state" IMMICH_LIVE_UPGRADED=1 ;;
  *) sed -n '2,16p' "$0"; exit 2 ;;
esac
