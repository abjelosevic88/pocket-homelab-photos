#!/usr/bin/env python3
"""The S100 plan: which source photo each synthetic image is cut from, the crop, the size,
the JPEG quality, the date and the place. Deterministic for a given source list and seed.

  s100_plan.py SOURCE_LIST PLAN_OUT [COUNT] [SEED]

SOURCE_LIST: paths relative to the S18 folder, one per line (JPEG and HEIC are used).
PLAN_OUT: one line per source, tab separated:
  src  then for each image cut from it: out|fx|fy|fw|fh|long_edge|quality|date|offset|lat|lon
"""
import random
import sys

CITIES = [  # name, lat, lon, UTC offset
    ("Sarajevo", 43.856, 18.413, "+01:00"), ("Mostar", 43.343, 17.808, "+01:00"),
    ("Banja Luka", 44.772, 17.191, "+01:00"), ("Tuzla", 44.538, 18.676, "+01:00"),
    ("Zagreb", 45.815, 15.982, "+01:00"), ("Split", 43.508, 16.440, "+01:00"),
    ("Dubrovnik", 42.650, 18.094, "+01:00"), ("Belgrade", 44.787, 20.457, "+01:00"),
    ("Novi Sad", 45.267, 19.833, "+01:00"), ("Ljubljana", 46.056, 14.506, "+01:00"),
    ("Podgorica", 42.441, 19.263, "+01:00"), ("Kotor", 42.425, 18.771, "+01:00"),
    ("Vienna", 48.208, 16.373, "+01:00"), ("Munich", 48.137, 11.576, "+01:00"),
    ("Berlin", 52.520, 13.405, "+01:00"), ("Zurich", 47.377, 8.541, "+01:00"),
    ("Paris", 48.857, 2.352, "+01:00"), ("Rome", 41.903, 12.496, "+01:00"),
    ("Venice", 45.441, 12.316, "+01:00"), ("Barcelona", 41.385, 2.173, "+01:00"),
    ("Madrid", 40.417, -3.704, "+01:00"), ("Lisbon", 38.722, -9.139, "+00:00"),
    ("London", 51.507, -0.128, "+00:00"), ("Amsterdam", 52.368, 4.904, "+01:00"),
    ("Prague", 50.076, 14.438, "+01:00"), ("Budapest", 47.498, 19.040, "+01:00"),
    ("Istanbul", 41.008, 28.978, "+03:00"), ("Athens", 37.984, 23.728, "+02:00"),
    ("Stockholm", 59.329, 18.069, "+01:00"), ("Oslo", 59.914, 10.752, "+01:00"),
    ("New York", 40.713, -74.006, "-05:00"), ("Chicago", 41.878, -87.630, "-06:00"),
    ("San Francisco", 37.775, -122.419, "-08:00"), ("Toronto", 43.653, -79.383, "-05:00"),
    ("Tokyo", 35.676, 139.650, "+09:00"), ("Seoul", 37.567, 126.978, "+09:00"),
    ("Bangkok", 13.756, 100.502, "+07:00"), ("Dubai", 25.205, 55.271, "+04:00"),
    ("Sydney", -33.869, 151.209, "+10:00"), ("Cape Town", -33.925, 18.424, "+02:00"),
]
MAKES = [("Apple", "iPhone 12"), ("Apple", "iPhone 15 Pro"), ("SONY", "ILCE-7M3"),
         ("Canon", "Canon EOS 80D"), ("samsung", "SM-G991B"), ("Google", "Pixel 8"),
         ("NIKON CORPORATION", "NIKON D7500"), ("FUJIFILM", "X-T4")]


def main():
    src_list, out = sys.argv[1], sys.argv[2]
    count = int(sys.argv[3]) if len(sys.argv) > 3 else 100_000
    seed = int(sys.argv[4]) if len(sys.argv) > 4 else 100
    srcs = sorted({l.strip() for l in open(src_list) if l.strip().lower().endswith((".jpg", ".jpeg", ".heic"))})
    rnd = random.Random(seed)
    per = [count // len(srcs)] * len(srcs)
    for i in rnd.sample(range(len(srcs)), count - sum(per)):
        per[i] += 1
    start = 1104537600  # 2005-01-01
    span = 1764460800 - start  # .. 2025-11-30
    n = 0
    with open(out, "w") as f:
        for src, k in zip(srcs, per):
            parts = [src]
            for _ in range(k):
                n += 1
                fw, fh = rnd.uniform(0.5, 0.95), rnd.uniform(0.5, 0.95)
                fx, fy = rnd.uniform(0, 1 - fw), rnd.uniform(0, 1 - fh)
                long_edge = int(rnd.triangular(1600, 3000, 1700))
                quality = rnd.choice([72, 75, 78, 80])
                t = start + rnd.randrange(span)
                y, mo, d, hh, mi, ss = __import__("time").gmtime(t)[:6]
                date = f"{y:04d}:{mo:02d}:{d:02d} {hh:02d}:{mi:02d}:{ss:02d}"
                if rnd.random() < 0.75:
                    city = rnd.choice(CITIES)
                    lat = round(city[1] + rnd.uniform(-0.04, 0.04), 6)
                    lon = round(city[2] + rnd.uniform(-0.04, 0.04), 6)
                    off = city[3]
                else:
                    lat = lon = ""
                    off = "+01:00"
                make, model = rnd.choice(MAKES)
                name = f"{(n - 1) // 1000:03d}/P100_{n:06d}.jpg"
                parts.append("|".join(str(v) for v in (name, f"{fx:.4f}", f"{fy:.4f}", f"{fw:.4f}", f"{fh:.4f}",
                                                       long_edge, quality, date, off, lat, lon, make, model)))
            if k:
                f.write("\t".join(parts) + "\n")
    print(f"{n} images from {len(srcs)} sources -> {out}", file=sys.stderr)


if __name__ == "__main__":
    main()
