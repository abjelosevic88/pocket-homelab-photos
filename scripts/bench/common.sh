# Shared settings for the benchmark scripts (sourced). Override any of them in the environment.
BENCH_ROOT="${BENCH_ROOT:-/mnt/storage/photos-bench}"           # local NVMe: all bench data lives here
S18_SRC="${S18_SRC:-$HOME/media/photos/upload/48198b33-d060-4b68-a89a-6f5947b3c0af}"  # the real library (NFS, mounted read-only)
S100_SRC="${S100_SRC:-$BENCH_ROOT/s100}"
POCKET_PORT="${POCKET_PORT:-18461}"
IMMICH_PORT="${IMMICH_PORT:-18462}"
# pocket-photos:local was rebuilt as 0.24.0 during the bench; the runs use that image under a fixed tag
POCKET_IMAGE="${POCKET_IMAGE:-photosbench/pocket-photos:0.24.0}"
POCKET_ML_IMAGE="${POCKET_ML_IMAGE:-pocket-photos-ml:dev-openvino}"
IMMICH_SERVER_IMAGE="${IMMICH_SERVER_IMAGE:-ghcr.io/immich-app/immich-server:v3.4.2@sha256:fc880c1bf665b4aab1e74c15e56ab871225989cd546536e6b77e771869af06bd}"
# Immich publishes no v3.4.2-openvino; the live server runs v3.4.1-openvino (this digest) too.
IMMICH_ML_IMAGE="${IMMICH_ML_IMAGE:-ghcr.io/immich-app/immich-machine-learning:v3-openvino@sha256:97f60b06c5938c326d3ba416bcf24bc94d233f34554c05f3b76336f98ffd5ea9}"
RENDER_GID="${RENDER_GID:-$(stat -c %g /dev/dri/renderD128)}"
BENCH_USER=bench@bench.local
BENCH_PASS=benchbench-123
export TMPDIR="$BENCH_ROOT/tmp" GOTMPDIR="$BENCH_ROOT/tmp"; mkdir -p "$TMPDIR"
space_ok() { # stop before a long step when /tmp or / runs low
  local t r; t=$(df --output=avail -k /tmp | tail -1); r=$(df --output=avail -k / | tail -1)
  # / only holds the host's own files (Docker lives on /mnt/storage): ROOT_MIN_GB guards the box, not the bench
  if (( t < 150*1024 || r < ${ROOT_MIN_GB:-10}*1024*1024 )); then echo "low space: /tmp ${t} KB, / ${r} KB free" >&2; return 1; fi
}
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RESULTS="${RESULTS:-$BENCH_ROOT/results}"
mkdir -p "$RESULTS"
log() { echo "[$(date +%H:%M:%S)] $*" >&2; }
# sets: s18 (the real library), s100 (gen-s100.sh), tiny (76 files of S18 copied, to check the scripts)
src_for() { case "$1" in s18) echo "$S18_SRC" ;; s100) echo "$S100_SRC" ;; tiny) echo "$BENCH_ROOT/tiny" ;; *) echo "unknown set $1" >&2; return 2 ;; esac; }
