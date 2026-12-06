#!/usr/bin/env bash
# File a Pocket Projects issue about a failed Immich test or update, once per KEY.
#
#   file-issue.sh KEY TITLE BODY_FILE
#
# Reads PROJECTS_URL, PROJECTS_TOKEN (a Projects API token: Projects → Settings → API tokens) and
# PROJECTS_TEAM (team key) from $IMMICH_ISSUE_ENV (default ~/.config/pocket-photos-immich/projects.env).
# The same KEY is filed again only after 7 days. Without a token, or when Projects can't be
# reached, the issue waits in $STATE_DIR/pending-issues/ and goes out with the next call.
# Exit 0 when filed or queued.
set -uo pipefail

STATE_DIR="${IMMICH_TEST_STATE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/pocket-photos-immich}"
ENV_FILE="${IMMICH_ISSUE_ENV:-$HOME/.config/pocket-photos-immich/projects.env}"
FILED="$STATE_DIR/filed-issues"
PENDING="$STATE_DIR/pending-issues"
mkdir -p "$PENDING"; touch "$FILED"
export PATH="$HOME/.nix-profile/bin:/usr/local/bin:/usr/bin:/bin:$PATH"

key="$1" title="$2" body_file="$3"
log() { echo "[file-issue] $*" >&2; }

PROJECTS_URL="" PROJECTS_TOKEN="" PROJECTS_TEAM=""
# shellcheck disable=SC1090
[[ -r "$ENV_FILE" ]] && . "$ENV_FILE"

recent() { # KEY: filed in the last 7 days?
  local k="$1" when
  when=$(awk -F'\t' -v k="$k" '$1 == k { w = $2 } END { print w }' "$FILED")
  [[ -n "$when" ]] && (( $(date +%s) - when < 7 * 86400 ))
}

post() { # KEY TITLE BODY_FILE → 0 when filed
  local k="$1" t="$2" b="$3" payload code
  [[ -n "$PROJECTS_URL" && -n "$PROJECTS_TOKEN" && -n "$PROJECTS_TEAM" ]] || return 1
  payload=$(jq -n --arg team "$PROJECTS_TEAM" --arg title "$t" --rawfile desc "$b" \
    '{team: $team, title: $title, description: $desc, priority: 2, labels: ["immich"], source_ref: "pocket-photos-immich"}')
  code=$(curl -sS -o "$STATE_DIR/.issue-answer" -w '%{http_code}' -m 20 -X POST "$PROJECTS_URL/api/v1/issues" \
    -H "X-API-Key: $PROJECTS_TOKEN" -H 'Content-Type: application/json' -H "Idempotency-Key: pocket-photos-immich-$k-$(date +%Y%m%d)" \
    --data-binary "$payload") || return 1
  if [[ "$code" == 200 || "$code" == 201 ]]; then
    printf '%s\t%s\t%s\n' "$k" "$(date +%s)" "$(jq -r '.identifier // .ref // .id // ""' "$STATE_DIR/.issue-answer" 2>/dev/null)" >>"$FILED"
    log "filed: $t"
    return 0
  fi
  log "Projects answered $code: $(head -c 300 "$STATE_DIR/.issue-answer")"
  return 1
}

# what waited for a token or for Projects first
for f in "$PENDING"/*.issue; do
  [[ -e "$f" ]] || continue
  pk=$(sed -n 1p "$f"); pt=$(sed -n 2p "$f")
  tail -n +3 "$f" >"$f.body"
  if recent "$pk" || post "$pk" "$pt" "$f.body"; then rm -f -- "$f" "$f.body"; else rm -f -- "$f.body"; fi
done

if recent "$key"; then log "already filed in the last 7 days: $key"; exit 0; fi
if post "$key" "$title" "$body_file"; then exit 0; fi
safe=$(tr -c 'A-Za-z0-9._-' '_' <<<"$key")
{ echo "$key"; echo "$title"; cat "$body_file"; } >"$PENDING/$safe.issue"
log "queued (no Projects token in $ENV_FILE yet, or Projects unreachable): $title"
exit 0
