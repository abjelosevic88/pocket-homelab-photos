# Pocket Photos (native) vs Immich: the benchmark scripts

The report is [docs/benchmark.md](../../docs/benchmark.md); raw numbers in `docs/benchmark-raw/`.

Rerun (one system at a time, never both; all data under `BENCH_ROOT`, default `/mnt/storage/photos-bench`):

```sh
scripts/bench/gen-s100.sh                 # S100: 100,000 JPEGs cut from S18 (deterministic: same sources, seed 100)
scripts/bench/pocket.sh run s18           # Pocket first: it picks the months and places the latency run asks for
scripts/bench/immich.sh run s18
scripts/bench/pocket.sh idle s18; scripts/bench/immich.sh idle s18   # idle after a restart
scripts/bench/run-all.sh                  # or all of it, in order, detached (S100 as partial runs: PARTIAL_S=3600)
scripts/bench/analyze.py /mnt/storage/photos-bench/results/pocket-s18 docs/benchmark-raw/pocket-s18.json
scripts/bench/table.py docs/benchmark-raw s18 s100
scripts/bench/pocket.sh wipe s18 …        # remove a run's data (results stay)
```

| Script | What it does |
| --- | --- |
| `common.sh` | Paths, ports (Pocket 127.0.0.1:18461, Immich 127.0.0.1:18462), images, the `/tmp`-and-`/` space check |
| `gen-s100.sh`, `s100_plan.py`, `s100-worker.sh` | Make S100 inside `pocket-photos:local` (vips, exiftool) |
| `pocket.yml`, `pocket.sh` | Pocket bench stack (app 512 MB, ML add-on 2 GB on the iGPU), import through `WATCH_DIR` (`WATCH_AFTER=keep`) |
| `immich.yml`, `immich.sh` | Immich bench stack (no limits, ML on the iGPU), import as an external library |
| `sample.py` | cgroup v2 memory and CPU of every container of a stack, every 2 s |
| `progress.py` | Polls the catalog; notes when it is browsable, fully processed and when ML is done |
| `latency.py` | p50/p95 of the same questions on both systems, warm, 200 each |
| `analyze.py` | One run's raw files to its summary JSON (milestones recomputed from the raw counts; partial runs extrapolated) |
| `idle_summary.py`, `live.py` | Idle after a restart; the live containers, read-only |
| `run-all.sh`, `table.py` | Every run in order; the report's tables |

Nothing writes to `/tmp` (`TMPDIR` points into `BENCH_ROOT/tmp`). The sets are mounted read-only.
