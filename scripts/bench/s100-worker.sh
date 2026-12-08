#!/bin/sh
# One plan line (see s100_plan.py): decode the source once, cut each planned image from it,
# then stamp the dates, places and cameras with one exiftool run. Runs inside pocket-photos:local
# (vips, exiftool) with the S18 folder at /src (read-only) and the output at /out.
set -u
line="$1"
src=$(printf '%s' "$line" | cut -f1)
case "$line" in *"	"*) ;; *) exit 0 ;; esac  # a source with nothing cut from it
tmp=$(mktemp -d /work/s100.XXXXXX)
trap 'rm -rf "$tmp"' EXIT
# Up to 3200 px, upright (vips thumbnail rotates by EXIF), so the crop fractions apply to what is seen.
if ! vips thumbnail "/src/$src" "$tmp/base.v" 3200 --size down 2>"$tmp/err"; then
  echo "SKIP $src: $(head -c 200 "$tmp/err")" >&2
  exit 0
fi
W=$(vipsheader -f width "$tmp/base.v"); H=$(vipsheader -f height "$tmp/base.v")
args="$tmp/args"; : >"$args"
printf '%s' "$line" | cut -f2- | tr '\t' '\n' | while IFS='|' read -r name fx fy fw fh le q date off lat lon make model; do
  [ -n "$name" ] || continue
  set -- $(awk -v W="$W" -v H="$H" -v fx="$fx" -v fy="$fy" -v fw="$fw" -v fh="$fh" -v le="$le" 'BEGIN{
    x=int(fx*W); y=int(fy*H); w=int(fw*W); h=int(fh*H); if (w<16) w=16; if (h<16) h=16
    m=(w>h)?w:h; printf "%d %d %d %d %.6f\n", x, y, w, h, le/m }')
  x=$1 y=$2 w=$3 h=$4 scale=$5
  mkdir -p "/out/$(dirname "$name")"
  vips extract_area "$tmp/base.v" "$tmp/c.v" "$x" "$y" "$w" "$h" &&
    vips resize "$tmp/c.v" "/out/$name[Q=$q,keep=none]" "$scale" --kernel lanczos3 || { echo "FAIL $name" >&2; continue; }
  {
    echo "-DateTimeOriginal=$date"; echo "-CreateDate=$date"; echo "-OffsetTimeOriginal=$off"
    echo "-Make=$make"; echo "-Model=$model"
    if [ -n "$lat" ]; then
      echo "-GPSLatitude=$lat"; echo "-GPSLongitude=$lon"
      case "$lat" in -*) echo "-GPSLatitudeRef=S" ;; *) echo "-GPSLatitudeRef=N" ;; esac
      case "$lon" in -*) echo "-GPSLongitudeRef=W" ;; *) echo "-GPSLongitudeRef=E" ;; esac
    fi
    echo "-FileModifyDate=$date$off"; echo "-overwrite_original"; echo "-q"; echo "/out/$name"; echo "-execute"
  } >>"$args"
done
[ -s "$args" ] && exiftool -@ "$args" >/dev/null 2>&1
exit 0
