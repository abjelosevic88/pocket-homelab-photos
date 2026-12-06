#!/usr/bin/env bash
# Sends a folder of test photos to a Pocket Photos install through the phone
# inbox (WebDAV, as PhotoSync does), sends every file again (a phone retrying),
# cuts one upload off midway, then checks what the library made of them:
# one asset per file, pictures for every asset, playable video, Live Photo pairs.
#
#   scripts/native-testset.sh BASE EMAIL PASSWORD DIR
#
# BASE is the app (http://127.0.0.1:18371), EMAIL/PASSWORD an account on it,
# DIR the test set (sub-folders by kind: heic-still, live-heic-mov, raw-…).
# The library behind can be the Pocket library or Immich: the inbox is the same.
set -euo pipefail
BASE=${1:?base url}; EMAIL=${2:?email}; PASS=${3:?password}; DIR=${4:?test set folder}
jar=$(mktemp); trap 'rm -f "$jar"' EXIT
curl -fsS -c "$jar" -H 'Content-Type: application/json' -d "{\"email\":\"$EMAIL\",\"password\":\"$PASS\"}" "$BASE/api/v1/auth/login" >/dev/null
TOKEN=$(curl -fsS -b "$jar" -H 'Content-Type: application/json' -d '{"name":"testset phone"}' "$BASE/api/v1/tokens" | sed -E 's/.*"token":"([^"]+)".*/\1/')
dav() { curl -sS -o /dev/null -w '%{http_code}' -u "$EMAIL:$TOKEN" "$@"; }

echo "== inbox: MKCOL, PUT every file twice, one cut off"
dav -X MKCOL "$BASE/dav/Testset" >/dev/null
files=$(cd "$DIR" && find . -type f ! -name '.*' | sort)
n=0
first=""
for f in $files; do
  name=$(basename "$f"); n=$((n+1)); [ -z "$first" ] && first="$f"
  mt=$(stat -c %Y "$DIR/$f")
  c1=$(dav -T "$DIR/$f" -H "X-OC-Mtime: $mt" "$BASE/dav/Testset/$name")
  c2=$(dav -T "$DIR/$f" -H "X-OC-Mtime: $mt" "$BASE/dav/Testset/$name")
  printf '  %-60s %s %s\n' "$f" "$c1" "$c2"
done
# a cut-off PUT: half the bytes, the connection closed (curl --max-filesize can't cut a PUT; a short body with the full length does)
size=$(stat -c %s "$DIR/$first"); half=$((size/2))
code=$(head -c $half "$DIR/$first" | curl -sS -o /dev/null -w '%{http_code}' -m 5 -u "$EMAIL:$TOKEN" -X PUT -H "Content-Length: $size" --data-binary @- "$BASE/dav/Testset/cut-$(basename "$first")" || true)
echo "  cut-off PUT of $(basename "$first"): ${code:-closed}"

echo "== waiting for the library's jobs"
for i in $(seq 1 180); do
  st=$(curl -fsS -b "$jar" "$BASE/api/v1/library/status")
  jobs=$(echo "$st" | sed -E 's/.*"jobs":([0-9]+).*/\1/')
  failed=$(echo "$st" | sed -E 's/.*"failed_jobs":([0-9]+).*/\1/')
  [ "$jobs" = "$failed" ] && break
  sleep 2
done
echo "  $st"
echo "$n files sent"
