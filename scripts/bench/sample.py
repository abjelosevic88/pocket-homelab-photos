#!/usr/bin/env python3
"""Sample memory and CPU of a set of containers from cgroup v2 every INTERVAL seconds.

  sample.py OUT.jsonl INTERVAL NAME [NAME...]

One JSON line per sample: {"t": unix time, "c": {name: {cur, anon, file, inactive_file, shmem,
swap, peak, cpu_usec}}}. A container that isn't running is left out of that sample. Runs until
killed. Container IDs are looked up again when a name stops resolving (a restart).
"""
import json
import os
import subprocess
import sys
import time

CG = "/sys/fs/cgroup/system.slice/docker-{}.scope"


def cid(name):
    try:
        out = subprocess.run(["docker", "inspect", "-f", "{{.State.Running}} {{.Id}}", name],
                             capture_output=True, text=True, timeout=10).stdout.split()
        return out[1] if out and out[0] == "true" else None
    except Exception:
        return None


def read(path):
    with open(path) as f:
        return f.read()


def one(d):
    st = {}
    for line in read(d + "/memory.stat").splitlines():
        k, v = line.split()
        if k in ("anon", "file", "inactive_file", "shmem"):
            st[k] = int(v)
    cpu = 0
    for line in read(d + "/cpu.stat").splitlines():
        k, v = line.split()
        if k == "usage_usec":
            cpu = int(v)
    out = {"cur": int(read(d + "/memory.current")), "cpu_usec": cpu, **st}
    for k, f in (("peak", "memory.peak"), ("swap", "memory.swap.current")):
        try:
            out[k] = int(read(d + "/" + f))
        except Exception:
            pass
    return out


def main():
    out, interval, names = sys.argv[1], float(sys.argv[2]), sys.argv[3:]
    ids = {}
    with open(out, "a", buffering=1) as f:
        while True:
            t = time.time()
            sample = {}
            for n in names:
                if n not in ids or not ids[n] or not os.path.isdir(CG.format(ids[n])):
                    ids[n] = cid(n)
                if ids[n]:
                    try:
                        sample[n] = one(CG.format(ids[n]))
                    except Exception:
                        ids[n] = None
            f.write(json.dumps({"t": round(t, 3), "c": sample}) + "\n")
            time.sleep(max(0.0, interval - (time.time() - t)))


if __name__ == "__main__":
    main()
