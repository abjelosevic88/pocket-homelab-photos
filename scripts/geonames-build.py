#!/usr/bin/env python3
"""Build internal/geonames/places.tsv.gz from GeoNames (CC BY 4.0, https://www.geonames.org):
cities1000.zip, admin1CodesASCII.txt and countryInfo.txt from https://download.geonames.org/export/dump/.

    python3 -I scripts/geonames-build.py DOWNLOAD_DIR internal/geonames/places.tsv.gz

The file has three sections, each line tab-separated:
    C <code> <country name>
    A <code>.<admin1> <state/region name>
    <name> <code> <admin1> <lat> <lon> <population>   (coordinates to 3 decimals, about 100 m)
"""
import gzip, io, sys, zipfile

src, out = sys.argv[1], sys.argv[2]
lines = []
for l in open(f"{src}/countryInfo.txt", encoding="utf-8"):
    if l.startswith("#"):
        continue
    f = l.rstrip("\n").split("\t")
    if len(f) > 4 and f[0]:
        lines.append(f"C\t{f[0]}\t{f[4]}")
for l in open(f"{src}/admin1CodesASCII.txt", encoding="utf-8"):
    f = l.rstrip("\n").split("\t")
    if len(f) >= 2:
        lines.append(f"A\t{f[0]}\t{f[1]}")
rows = []
with zipfile.ZipFile(f"{src}/cities1000.zip") as z:
    with z.open("cities1000.txt") as fh:
        for l in io.TextIOWrapper(fh, encoding="utf-8"):
            f = l.rstrip("\n").split("\t")
            name, lat, lon, fclass, fcode, cc, a1 = f[1], float(f[4]), float(f[5]), f[6], f[7], f[8], f[10]
            pop = int(f[14] or 0)
            # towns, not parts of towns (PPLX: "Stari Grad", "Paris 04") or places that are gone
            if fclass != "P" or fcode in ("PPLX", "PPLH", "PPLQ", "PPLW", "PPLCH") or not name or "\t" in name:
                continue
            rows.append(f"{name}\t{cc}\t{a1}\t{lat:.3f}\t{lon:.3f}\t{pop}")
rows.sort(key=lambda r: (float(r.split("\t")[3]), float(r.split("\t")[4])))
data = ("\n".join(lines + rows) + "\n").encode("utf-8")
with gzip.GzipFile(out, "wb", compresslevel=9, mtime=0) as g:
    g.write(data)
print(f"{len(rows)} places, {len(data)} bytes, written to {out}")
