#!/usr/bin/env bash
# Nightly Immich check (systemd: pocket-photos-immich-nightly.timer). Runs from its own clone of
# main, updated first, so a half-edited checkout never decides anything.
#
#  1. The pinned Immich (internal/immichpin/pin.json) and both ends of the tested external range:
#     a fresh Immich each, full contract + Pocket Photos' own code (run.sh contract).
#  2. The newest stable Immich release, when it is newer than what the bundled install runs
#     (a candidate): a fresh Immich at the candidate, and an upgrade from the running images
#     with the library checked afterwards (run.sh upgrade). The result, with the exact image
#     digests that were tested, goes to $STATE_DIR/candidates.json; the updater
#     (~/container-autoupdate/immich-gate.sh) moves the bundled Immich only to a candidate
#     that passed there.
#  3. Any failure files a Pocket Projects issue (file-issue.sh) and sends an alert.
#
# Settings (environment): IMMICH_PRODUCTION_ENV — the bundled install's .env, whose
# IMMICH_SERVER_IMAGE an upgrade starts from (default: the pin); IMMICH_NIGHTLY_CANDIDATE — test
# this release instead of the newest stable one.
set -uo pipefail
export PATH="$HOME/.nix-profile/bin:/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin"

STATE_DIR="${IMMICH_TEST_STATE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/pocket-photos-immich}"
SRC="${IMMICH_NIGHTLY_SRC:-$HOME/.local/share/pocket-photos-immich/src}"
ORIGIN="${IMMICH_NIGHTLY_ORIGIN:-git@github.com:abjelosevic88/pocket-homelab-photos.git}"
LOGS="$STATE_DIR/logs"
CANDIDATES="$STATE_DIR/candidates.json"
NOTIFY="${APPRISE_NOTIFY:-$HOME/bin/apprise-notify}"
mkdir -p "$LOGS"
find "$LOGS" -name '*.log' -mtime +30 -delete 2>/dev/null

# ---- run from a fresh copy of main (re-exec once it is updated) ----
if [[ "${IMMICH_NIGHTLY_UPDATED:-}" != 1 ]]; then
  if [[ ! -d "$SRC/.git" ]]; then
    mkdir -p "$(dirname "$SRC")"; git clone -q "$ORIGIN" "$SRC" || { echo "clone failed" >&2; exit 1; }
  fi
  git -C "$SRC" fetch -q origin main && git -C "$SRC" checkout -q --detach origin/main || echo "could not update $SRC; using what is there" >&2
  IMMICH_NIGHTLY_UPDATED=1 exec "$SRC/scripts/immich-live/nightly.sh" "$@"
fi

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"
PIN="$REPO/internal/immichpin/pin.json"
DAY=$(date +%Y%m%d)
LOG="$LOGS/nightly-$DAY.log"
exec > >(tee -a "$LOG") 2>&1
exec 8>"$STATE_DIR/.nightly.lock"; flock -n 8 || { echo "a nightly run is already going"; exit 0; }
# the test stack is one per machine: wait (up to 2 h) for a hand run or a rehearsal to finish
exec 7>"${XDG_RUNTIME_DIR:-/tmp}/pocket-photos-immichtest.lock"
flock -w 7200 7 || { echo "the Immich test stack stayed busy for 2 hours; skipping tonight"; exit 0; }
export IMMICH_TEST_LOCK_HELD=1

log() { echo "[$(date +%H:%M:%S)] $*"; }
ver() { local t="${1%@*}"; t="${t##*:}"; t="${t#v}"; echo "${t%%-*}"; }
newer() { [[ "$1" != "$2" && "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -n1)" == "$1" ]]; } # is $1 > $2
digest_of() { docker buildx imagetools inspect "$1" --format '{{json .Manifest.Digest}}' 2>/dev/null | tr -d '"'; }
image_at() { # REPO TAG → repo:tag@digest, or "" when the tag doesn't exist
  local d; d=$(digest_of "$1:$2"); [[ -n "$d" ]] && echo "$1:$2@$d"
}
FAILURES=()

record() { # KIND VERSION RESULT SERVER ML ML_OPENVINO FROM
  local tmp; tmp=$(mktemp)
  [[ -s "$CANDIDATES" ]] || echo '{}' >"$CANDIDATES"
  jq --arg kind "$1" --arg v "$2" --arg r "$3" --arg s "$4" --arg m "$5" --arg o "$6" --arg from "$7" \
     --arg at "$(date -u +%FT%TZ)" --arg log "$LOG" \
     '.[$kind][$v] = {result: $r, server: $s, machine_learning: $m, machine_learning_openvino: $o, upgraded_from: $from, tested_at: $at, log: $log}' \
     "$CANDIDATES" >"$tmp" && mv "$tmp" "$CANDIDATES"
}

fail() { # KEY TITLE LINES…
  local key="$1" title="$2" body; shift 2
  FAILURES+=("$title")
  body=$(mktemp)
  {
    echo "The nightly Immich test failed on $(hostname) at $(date '+%F %H:%M')."
    echo
    printf '%s\n' "$@"
    echo
    echo "Log: \`$LOG\` (last lines below). Rerun by hand: \`$REPO/scripts/immich-live/run.sh contract\`."
    echo "Until this is fixed the updater keeps the bundled Immich where it is."
    echo
    echo '```'
    tail -n 60 "$LOG" | sed 's/\x1b\[[0-9;]*m//g'
    echo '```'
  } >"$body"
  "$HERE/file-issue.sh" "$key" "$title" "$body"
  rm -f "$body"
}

log "nightly Immich check from $(git -C "$REPO" rev-parse --short HEAD 2>/dev/null)"
PIN_VERSION=$(jq -r .version "$PIN")
PIN_SERVER=$(jq -r .server "$PIN")
PIN_ML=$(jq -r .machine_learning "$PIN")

# ---- 1. the pin and the tested external range ----
log "=== pinned Immich $PIN_VERSION ==="
if "$HERE/run.sh" contract "$PIN_SERVER" "$PIN_ML"; then
  record pinned "$PIN_VERSION" passed "$PIN_SERVER" "$PIN_ML" "" ""
else
  record pinned "$PIN_VERSION" failed "$PIN_SERVER" "$PIN_ML" "" ""
  fail "pinned-$PIN_VERSION" "Pocket Photos fails against its pinned Immich $PIN_VERSION" \
    "The contract or Pocket Photos' own live test failed against the Immich release it ships with."
fi
for end in $(jq -r '.tested_external.min, .tested_external.max' "$PIN" | sort -u); do
  [[ "$end" == "$PIN_VERSION" ]] && continue
  s=$(image_at ghcr.io/immich-app/immich-server "v$end"); m=$(image_at ghcr.io/immich-app/immich-machine-learning "v$end")
  log "=== tested external range end: Immich $end ==="
  if [[ -n "$s" && -n "$m" ]] && "$HERE/run.sh" contract "$s" "$m"; then
    record external "$end" passed "$s" "$m" "" ""
  else
    record external "$end" failed "$s" "$m" "" ""
    fail "external-$end" "Pocket Photos fails against Immich $end (an end of its published tested range)" \
      "Pocket Photos says it was tested with Immich $(jq -r '.tested_external.min' "$PIN") to $(jq -r '.tested_external.max' "$PIN"); $end no longer passes."
  fi
done

# ---- 2. a candidate: the newest stable release, newer than the bundled install ----
FROM_SERVER="$PIN_SERVER" FROM_ML="$PIN_ML"
if [[ -n "${IMMICH_PRODUCTION_ENV:-}" && -r "$IMMICH_PRODUCTION_ENV" ]]; then
  ps=$(sed -n 's/^IMMICH_SERVER_IMAGE=//p' "$IMMICH_PRODUCTION_ENV" | tail -n1)
  [[ -n "$ps" ]] && FROM_SERVER="$ps"
fi
FROM_VERSION=$(ver "$FROM_SERVER")
# IMMICH_NIGHTLY_CANDIDATE=4.0.0-rc.0 tests a release by hand (a prerelease too); the updater still
# moves the bundled Immich only to a passed release, and to a new major only when approved.
LATEST="${IMMICH_NIGHTLY_CANDIDATE:-$(curl -fsS -m 30 'https://api.github.com/repos/immich-app/immich/releases?per_page=20' \
  | jq -r '[.[] | select(.draft == false and .prerelease == false) | .tag_name] | first // empty' | sed 's/^v//')}"
if [[ -z "$LATEST" ]]; then
  log "couldn't read Immich's releases; no candidate tonight"
elif newer "$LATEST" "$FROM_VERSION"; then
  log "=== candidate Immich $LATEST (bundled install runs $FROM_VERSION) ==="
  CS=$(image_at ghcr.io/immich-app/immich-server "v$LATEST")
  CM=$(image_at ghcr.io/immich-app/immich-machine-learning "v$LATEST")
  CO=$(image_at ghcr.io/immich-app/immich-machine-learning "v$LATEST-openvino")
  ok=1
  if [[ -z "$CS" || -z "$CM" ]]; then
    log "Immich $LATEST has no server or machine-learning image yet"; ok=0
  else
    "$HERE/run.sh" contract "$CS" "$CM" || ok=0
    # The upgrade starts from the plain ML image of the running release (OpenVINO can't be told
    # apart in a CPU-only test); the server is what migrates the library.
    if ((ok)); then "$HERE/run.sh" upgrade "$FROM_SERVER" "$PIN_ML" "$CS" "$CM" || ok=0; fi
  fi
  if ((ok)); then
    record candidates "$LATEST" passed "$CS" "$CM" "$CO" "$FROM_VERSION"
    log "candidate Immich $LATEST PASSED; the updater may move the bundled Immich to it"
  else
    record candidates "$LATEST" failed "$CS" "$CM" "$CO" "$FROM_VERSION"
    fail "candidate-$LATEST" "Immich $LATEST failed the live upgrade test; the bundled update is blocked" \
      "Immich $LATEST is out. Before the bundled Immich (now $FROM_VERSION) moves to it, a fresh Immich $LATEST and an upgrade of a filled $FROM_VERSION library must pass the contract and Pocket Photos' own tests. They didn't, so the updater stays on $FROM_VERSION." \
      "Fix Pocket Photos (or wait for an Immich fix), then the next nightly run tests again."
  fi
else
  log "no newer stable Immich than $FROM_VERSION (latest $LATEST)"
fi

if ((${#FAILURES[@]})); then
  "$NOTIFY" pocket-photos-immich "Immich nightly test FAILED" "$(printf '%s\n' "${FAILURES[@]}") Log: $LOG" failure >/dev/null 2>&1 || true
  exit 1
fi
log "all passed"
