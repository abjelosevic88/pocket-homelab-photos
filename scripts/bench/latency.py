#!/usr/bin/env python3
"""Warm request latency of a bench stack, one request at a time over a kept-alive connection.

  latency.py pocket BASE_URL OUT.json --token T --cookie C [--n 200] [--month YYYY-MM] [--cities a,b,...]
  latency.py immich BASE_URL OUT.json --key K --bearer B [--n 200] [--month YYYY-MM] [--cities a,b,...]

The same questions on both:
  buckets      the timeline's months         Pocket GET /api/v1/photos/timeline
                                             Immich GET /api/timeline/buckets
  month        one month's photos (<= 1000)  Pocket POST /api/v1/photos/search {from, until, limit 1000}
                                             Immich GET /api/timeline/bucket (what its web app asks), and
                                             POST /api/search/metadata {takenAt range, size 1000} (month_search)
  page120      the first screen of a month   Pocket search {before, limit 120} (what its grid asks)
                                             Immich search/metadata {takenAt lt, size 120}
  city         photos in a place             Pocket search {text: city, match: metadata} (FTS) and {city} (city_filter)
                                             Immich search/metadata {filter.city eq}
  smart        smart search, 100 best        Pocket search {text, match: smart, limit 100}
                                             Immich POST /api/search/smart {query, size 100}
Each question cycles through its variants (months/cities/phrases), is asked a few times to warm
up, then N times measured. Both auth ways are measured (Pocket: API token and session cookie;
Immich: API key and session bearer).
"""
import argparse
import calendar
import http.client
import json
import statistics
import time
import urllib.parse

SMART = ["a dog", "beach at sunset", "snowy mountains", "birthday cake", "a red car",
         "city street at night", "food on a plate", "people at a party", "forest path", "boat on a lake"]


class Client:
    def __init__(self, base, headers):
        u = urllib.parse.urlparse(base)
        self.host, self.port, self.headers = u.hostname, u.port, headers
        self.conn = http.client.HTTPConnection(self.host, self.port, timeout=120)

    def req(self, method, path, body=None):
        h = dict(self.headers)
        data = None
        if body is not None:
            data = json.dumps(body).encode()
            h["Content-Type"] = "application/json"
        for attempt in range(2):
            try:
                t = time.perf_counter()
                self.conn.request(method, path, body=data, headers=h)
                r = self.conn.getresponse()
                raw = r.read()
                dt = time.perf_counter() - t
                if r.status >= 400:
                    raise RuntimeError(f"{method} {path}: {r.status} {raw[:200]!r}")
                return dt, raw
            except (http.client.HTTPException, ConnectionError, OSError):
                if attempt:
                    raise
                self.conn.close()
                self.conn = http.client.HTTPConnection(self.host, self.port, timeout=120)


def month_range(m):
    y, mo = int(m[:4]), int(m[5:7])
    last = calendar.monthrange(y, mo)[1]
    nxt = f"{y + (mo == 12):04d}-{mo % 12 + 1:02d}-01T00:00:00Z"
    return f"{m}-01T00:00:00Z", f"{m}-{last:02d}T23:59:59Z", nxt


def count(raw, kind):
    v = json.loads(raw)
    if kind == "list":
        return len(v)
    if kind == "items":
        return len(v.get("items") or [])
    if kind == "assets":
        return len(v["assets"]["items"])
    if kind == "columns":
        return len(v.get("id") or [])
    return 0


def pocket_questions(months, cities):
    q = {"buckets": [("GET", "/api/v1/photos/timeline", None, "list")]}
    q["month"] = []
    q["page120"] = []
    for m in months:
        a, b, nxt = month_range(m)
        q["month"].append(("POST", "/api/v1/photos/search", {"from": a, "until": b, "limit": 1000, "archived": False, "sort": "taken", "order": "desc"}, "items"))
        q["page120"].append(("POST", "/api/v1/photos/search", {"before": nxt, "limit": 120, "archived": False, "sort": "taken", "order": "desc"}, "items"))
    q["city"] = [("POST", "/api/v1/photos/search", {"text": c, "match": "metadata", "limit": 100}, "items") for c in cities]
    q["city_filter"] = [("POST", "/api/v1/photos/search", {"city": c, "limit": 100}, "items") for c in cities]
    q["smart"] = [("POST", "/api/v1/photos/search", {"text": s, "match": "smart", "limit": 100}, "items") for s in SMART]
    return q


def immich_questions(months, cities, buckets):
    q = {"buckets": [("GET", "/api/timeline/buckets?visibility=timeline&isTrashed=false&order=desc", None, "list")]}
    q["month"], q["month_search"], q["page120"] = [], [], []
    for m in months:
        a, b, nxt = month_range(m)
        tb = buckets.get(m, m + "-01")
        q["month"].append(("GET", "/api/timeline/bucket?" + urllib.parse.urlencode({"timeBucket": tb, "visibility": "timeline", "isTrashed": "false", "order": "desc"}), None, "columns"))
        f = {"trashedAt": {"eq": None}, "visibility": {"eq": "timeline"}}
        q["month_search"].append(("POST", "/api/search/metadata", {"filter": {**f, "takenAt": {"gte": a.replace("Z", ".000Z"), "lte": b.replace("Z", ".000Z")}},
                                                                   "size": 1000, "withExif": True, "orderBy": {"field": "fileCreatedAt", "direction": "desc"}}, "assets"))
        q["page120"].append(("POST", "/api/search/metadata", {"filter": {**f, "takenAt": {"lt": nxt.replace("Z", ".000Z")}},
                                                              "size": 120, "withExif": True, "orderBy": {"field": "fileCreatedAt", "direction": "desc"}}, "assets"))
    q["city"] = [("POST", "/api/search/metadata", {"filter": {"trashedAt": {"eq": None}, "city": {"eq": c}}, "size": 100, "withExif": True}, "assets") for c in cities]
    q["smart"] = [("POST", "/api/search/smart", {"query": s, "size": 100, "withExif": True, "filter": {"trashedAt": {"eq": None}}}, "assets") for s in SMART]
    return q


def run(client, questions, n, warm):
    out = {}
    for name, variants in questions.items():
        counts = []
        for i in range(max(warm, len(variants))):  # warm-up: every variant at least once
            m, p, b, k = variants[i % len(variants)]
            client.req(m, p, b)
        times = []
        for i in range(n):
            m, p, b, k = variants[i % len(variants)]
            dt, raw = client.req(m, p, b)
            times.append(dt * 1000)
            if i < len(variants):
                counts.append(count(raw, k))
        times.sort()
        out[name] = {"n": n, "variants": len(variants), "p50_ms": round(statistics.median(times), 2),
                     "p95_ms": round(times[int(0.95 * (n - 1))], 2), "p99_ms": round(times[int(0.99 * (n - 1))], 2),
                     "mean_ms": round(statistics.fmean(times), 2), "max_ms": round(times[-1], 2), "results_per_variant": counts,
                     "example": variants[0][1] if variants[0][2] is None else {"path": variants[0][1], "body": variants[0][2]}}
        print(f"  {name:12s} p50 {out[name]['p50_ms']:8.1f} ms  p95 {out[name]['p95_ms']:8.1f} ms  results {counts}", flush=True)
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("system", choices=["pocket", "immich"])
    ap.add_argument("base")
    ap.add_argument("out")
    ap.add_argument("--token")
    ap.add_argument("--cookie")
    ap.add_argument("--key")
    ap.add_argument("--bearer")
    ap.add_argument("--n", type=int, default=200)
    ap.add_argument("--warm", type=int, default=20)
    ap.add_argument("--months", default="")
    ap.add_argument("--cities", default="")
    ap.add_argument("--no-smart", action="store_true", help="ML was off: no smart search question")
    a = ap.parse_args()
    months = [m for m in a.months.split(",") if m]
    cities = [c for c in a.cities.split(",") if c]
    res = {"system": a.system, "base": a.base, "n": a.n, "months": months, "cities": cities, "smart": SMART, "auth": {}}
    if a.system == "pocket":
        qs = pocket_questions(months, cities)
        auths = {"api_token": {"Authorization": "Bearer " + a.token}, "session_cookie": {"Cookie": "pphotos_session=" + a.cookie}}
    else:
        c = Client(a.base, {"x-api-key": a.key})
        _, raw = c.req("GET", "/api/timeline/buckets?visibility=timeline&isTrashed=false&order=desc")
        buckets = {b["timeBucket"][:7]: b["timeBucket"] for b in json.loads(raw)}
        qs = immich_questions(months, cities, buckets)
        auths = {"api_key": {"x-api-key": a.key}, "session_bearer": {"Authorization": "Bearer " + a.bearer}}
    if a.no_smart:
        qs.pop("smart", None)
    for name, h in auths.items():
        print(f"{a.system} / {name}", flush=True)
        res["auth"][name] = run(Client(a.base, h), qs, a.n, a.warm)
    json.dump(res, open(a.out, "w"), indent=1)


if __name__ == "__main__":
    main()
