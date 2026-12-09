# Benchmark: the Pocket library (native) against Immich

Measured 2026-12-08 and 09 on the home server, one system at a time. Raw numbers are in
[benchmark-raw/](benchmark-raw/). The scripts are in [scripts/bench/](../scripts/bench/README.md).

**Short answer.** On the real library, Pocket is much **lighter** than Immich. Its peak memory during the
import was a sixth of Immich's, and it uses a fifth of Immich's memory at idle. As deployed (512 MB, one worker per
job kind), it is **not faster to import**: it became browsable 53 minutes after Immich (3 h 25 min against
2 h 32 min). Given 2 GB and Immich's job counts it **is faster**: browsable in **1 h 32 min**, an hour before Immich,
still at a third of Immich's peak memory. Its videos still finish later (one video worker on both).
Browsing at 18,837 is mixed: Pocket answers the first screen and a month in a few milliseconds, its timeline
month list is 4–5 times slower than Immich's (47 ms), and smart search is the same on both.
**At 100,000 photos** the first build did not keep up (timeline 607 ms, smart search 735 ms, 5 h 47 min to fill the
catalog). The fixes measured on 2026-12-09 (section "S100 after the fixes") changed that: the catalog with every
photo's details is ready in **25 min against Immich's 32**, the timeline answers in **0.6 ms against 52**, and smart
search in 343 ms against 413. Immich still makes thumbnails and smart-search vectors faster (308 against 237 a
minute), mostly because Pocket's ML add-on reads faces on the CPU.

## Setup

| | |
| --- | --- |
| Machine | Intel i5-10500T (6 cores, 12 threads), UHD 630 iGPU, 30 GB RAM, Linux 7.0, Docker 29.1.3, cgroup v2 |
| Storage | Bench data on local NVMe (`/mnt/storage`, WD SN730). S18 originals on the NAS over NFS (1 GbE), mounted **read-only** in every bench container |
| Load | The box runs ~40 other services. It had ~16 GB of swap in use the whole time, so both systems swapped a little at peak (in the table) |
| Pocket Photos | **0.24.0** (`pocket-photos:local` was rebuilt as 0.24.0 at 12:50, just before the S18 run; image `10b1c46bdae8`, later tagged `photosbench/pocket-photos:0.24.0`). Import, thumbnail and search code are unchanged from 0.23.0. `LIBRARY_DRIVER=native`, app `mem_limit 512m` as live. The app then sizes itself to 1 metadata, 1 picture and 1 video worker. `cap_drop: ALL` as live |
| Pocket ML add-on | `pocket-photos-ml:dev-openvino` (0.2.0), `mem_limit 2g`. Smart search (CLIP ViT-B/32) on the **iGPU**; faces (YuNet + SFace) on the CPU (the add-on only puts CLIP on the GPU). `ML_FEATURES=embed,faces`; OCR off; duplicates on (default) |
| Immich | Server `v3.4.2` (pinned digest), ML `v3.4.1-openvino` (the image live runs; there is no 3.4.2-openvino). Postgres 14 + VectorChord and Valkey 9, pinned as in `docker-compose.yml`. No memory limits, as live. ML on the **iGPU** (OpenVINO) for CLIP and faces. CLIP set to `ViT-B-32__openai` (the same model as Pocket and the live Immich); faces `buffalo_l` (default); **OCR off**; duplicate detection on (default); everything else default (thumbnail 3, metadata 5, video 1, smart search 2, faces 2 jobs at once) |
| Video | Software on both. The Pocket image has no Intel media driver, so QSV/VA-API fail in it; Immich's default is no acceleration. Pocket: libx264 `veryfast`, CRF 23, 2 threads, 720p. Immich: libx264 `ultrafast`, CRF 23, all threads, 720p, transcode "when required" |
| Import | Pocket: the watched folder (`WATCH_DIR`, `WATCH_AFTER=keep`, every 10 s) over the read-only set. It **copies** every original into its library. Immich: an **external library** over the read-only set. Nothing is copied (Immich's fastest path) |
| Ports | 127.0.0.1:18461 (Pocket), 127.0.0.1:18462 (Immich); own compose projects `photosbench-pocket` and `photosbench-immich` |

**S18** is the owner's library as Immich keeps it: 18,837 files (14,110 images, 4,727 videos, 77 GiB; 3,946 Live
Photo pairs). Sidecar `.xmp` files were not imported by Pocket (the watched folder takes media only); Immich read
them.

**S100** is 100,000 JPEGs, each cut from a real S18 photo (11,748 JPEG/HEIC sources, about 8.5 crops each).
Crops are random, 50–95 % of each side, long edge 1600–3000 px (most near 1700), quality 72–80. EXIF dates are
spread over 2005–2025; 75 % have GPS around 40 cities. Make and model are set. Images only, 36 GiB. It is
reproducible: `scripts/bench/gen-s100.sh` (seed 100, sorted source list, sha256 prefix `0a56a45166333348`).
Generating it took 95 min. vips crashed on 117 images, which were made again.

## How it was measured

- **Memory**: cgroup v2 of every container of the system, every 2 s, summed. "Used" is `memory.current −
  inactive_file`, what `docker stats` shows; it includes active page cache. "Anonymous" is the processes'
  own memory. Peak is the highest sum during the import. Idle is the mean of the 5 minutes from 5 to 10 minutes
  after all work was done. That is after both ML services' 5-minute model timeout.
- **Idle after a restart**: the same stack restarted, 10 minutes to settle, then 5 minutes sampled. For Pocket
  this is the fair idle number. Right after the import its watched folder still re-read all 18,837 files every 10 s.
  That is an artefact of using the watched folder for a bulk import, and it cost 14 % of a core.
- **CPU-seconds**: growth of `cpu.stat usage_usec` of all the system's containers from the import start to the
  last job.
- **Browsable**: every file in the catalog and every visible photo/video with its thumbnail. Immich makes none
  for the hidden video half of a Live Photo. Pocket's count is every asset. **ML done**: every photo with its
  smart-search vector and faces read, and no ML job left. Polled every 10 s from Pocket's SQLite (read-only)
  and from Immich's Postgres plus `GET /api/jobs`. A state counts once it has held for 60 s.
- **Latency**: warm, one request at a time over a kept-alive connection. Each question was asked 200 times,
  cycling through its variants after a warm-up. Five months and ten places are the same on both (the biggest
  months with ≤ 1000 photos and the commonest places in Pocket's catalog). The ten smart-search phrases are the
  same on both. Pocket used an API token, Immich an API key (as briefed). Browser sessions were measured too.

## Results: S18 (the real library, 18,837 files)

| | Pocket (native, 512 MB) | Immich |
| --- | --- | --- |
| Idle RAM after a restart, all containers ("used" / anonymous) | **249 / 130 MB** | 1,275 / 831 MB |
| Idle CPU after a restart (% of one core) | **1.9 %** | 2.4 % |
| Idle RAM right after the import ("used" / anonymous) | 426 / 233 MB | 1,006 / 552 MB |
| Idle CPU right after the import | 15.3 % (watched-folder re-scan, see above) | 4.7 % |
| Peak RAM during import ("used", all containers) | **1,998 MB** (app 512 at its limit, add-on 1,486) | 11,854 MB (server 10,489) |
| Peak RAM, anonymous only | **1,181 MB** | 4,523 MB |
| Peak swap in use | 604 MB | 1,379 MB |
| CPU-seconds, whole import | 78,879 | 82,587 |
| CPU-seconds to browsable | 66,086 | 69,379 |
| Generated files (thumbnails + encoded video + database) | **27.6 GiB** | 30.9 GiB |
| — thumbnails and previews | 3.6 GiB | 4.2 GiB |
| — encoded videos | 23.9 GiB (4,653 videos) | 26.3 GiB (4,470 videos) |
| — database | **0.10 GiB** (SQLite) | 0.46 GiB (Postgres folder; 0.34 GiB database) |
| Originals copied | yes, 77.3 GiB | no (external library) |
| ML model cache (not counted above) | 1.2 GiB | 2.9 GiB |
| Import → every file in the catalog with its metadata | **28 min** (1,681 s, copy included) | 32 min (1,920 s) |
| Import → browsable (all thumbnails) | 3 h 25 min (12,351 s) | **2 h 32 min** (9,170 s) |
| Import → ML done (smart search + faces) | 3 h 25 min (12,351 s) | **2 h 33 min** (9,190 s) |
| Import → videos encoded too | 4 h 27 min (16,041 s) | **3 h 08 min** (11,320 s) |
| Faces found / people made | 8,277 / 371 | 7,888 / 416 |

Immich had a row for every file 10 s after the scan started, but only a path: dates and places came with its
metadata jobs (the 32 min above). Pocket's catalog grew as it copied and hashed each file. It had every file in 24 min
and every file's metadata in 28 min.

Throughput while both were busy (the first hour after every file was in): Pocket 94 thumbnails a minute and
74 photos a minute through smart search and faces; Immich 79 and 79.

### Latency at 18,837 (p50 / p95 ms, warm, 200 requests each)

| Question | Pocket (API token) | Immich (API key) |
| --- | --- | --- |
| Timeline months (`/photos/timeline` · `/timeline/buckets`) | 47.2 / 55.2 | **10.3 / 11.7** |
| One month's photos, up to 1000 (search `from`/`until` · `/timeline/bucket`) | 6.7 / 9.4 | **5.0 / 7.5** |
| The same month as a metadata search (Immich `/search/metadata`) | – | 15.8 / 23.5 |
| First screen of a month, 120 (what each grid asks) | **2.6 / 3.5** | 6.5 / 11.4 |
| Place search (Pocket: words; Immich: `city` filter) | 12.1 / 23.0 | **6.0** / 22.9 |
| Place as a filter (Pocket `city`) | 38.0 / 43.7 | – |
| Smart search, 100 best | 81.0 / 99.6 | 79.7 / 96.3 |

With browser sessions (Pocket cookie, Immich bearer) the numbers are within a few ms of these (Pocket a little
faster: an API token is written back on every request). See `latency` in the raw JSON. All answers are well
under 100 ms at p95, except Pocket's smart search, which is just under.

Smart search is dominated by turning the words into a vector on the iGPU on both. Pocket returns only photos
above its score line (9–100 per phrase here); Immich always returns 100. One place, Tivat, got 0 results on Immich:
the two geocoders name places differently.

## Pocket S18 again, with 2 GB and Immich's job counts

The same import, run on 2026-12-09 (00:12–06:12), with the app at `mem_limit 2g` and the workers set to Immich's
defaults: 5 metadata, 3 thumbnail, 1 video (`NATIVE_*_WORKERS`; `workers_env` in the raw JSON). Raw:
`benchmark-raw/pocket-s18-w.json`. The script's milestone rule waited for 18,851 files; the watched folder took
18,850 (one file is not media), so the run ended at its 6-hour limit and the times below come from
`progress.jsonl` (polled every 10 s).

| | Pocket, 2 GB | Pocket, 512 MB | Immich |
| --- | --- | --- | --- |
| Import → every file in the catalog with its metadata | 35 min | **28 min** | 32 min |
| Import → browsable (all thumbnails) | **1 h 32 min** | 3 h 25 min | 2 h 32 min |
| Import → ML done (smart search + faces) | **1 h 32 min** | 3 h 25 min | 2 h 33 min |
| Import → videos encoded too | 4 h 42 min | 4 h 27 min | **3 h 08 min** |
| Peak RAM ("used" / anonymous) | 3,781 / 1,375 MB | **1,998 / 1,181 MB** | 11,854 / 4,523 MB |
| CPU-seconds, whole import | 82,354 | **78,879** | 82,587 |
| Idle RAM right after the import ("used" / anonymous) | 613 / 221 MB | 426 / 233 MB | 1,006 / 552 MB |
| Generated files | 27.6 GiB | 27.6 GiB | 30.9 GiB |

Latency at 2 GB is the same as at 512 MB (buckets 48.6 / 61.3, month 6.5 / 9.4, first screen 2.6 / 3.2, place
12.2 / 23.2, smart 84.1 / 106.5 ms p50 / p95).

So the import gap at 512 MB was concurrency, not the code: with more workers Pocket is browsable an hour before
Immich. Videos are slower because both run one video job; Pocket's runs libx264 `veryfast` on 2 threads while three
thumbnail jobs compete for the CPU, Immich's `ultrafast` on all threads. The catalog filled a little more slowly at
2 GB (35 against 28 min), likely five metadata jobs competing with the copy for the NFS share; not checked further.

## S100 (100,000 JPEGs, partial runs)

Neither system was run to the end: each filled its catalog with all 100,000, processed for a while, and was then
measured at 100k with its queues still busy. Raw: `benchmark-raw/immich-s100.json`, `benchmark-raw/pocket-s100-w.json`
(`partial: true`, `partial_window`). Pocket ran with 2 GB and Immich's job counts, as above.

| | Pocket, 2 GB | Immich |
| --- | --- | --- |
| Import → every file in the catalog | 5 h 47 min (20,801 s, watched folder, copy included) | **30 s** (external library scan) |
| Import → every file with its metadata | 5 h 47 min | **32 min** (1,940 s) |
| Processing rate (thumbnails / smart search / faces a minute) | 213 / 124 / 116 (last 13 min) | **308 / 308 / 308** (first hour) |
| Browsable, extrapolated from that rate | ~8 h 20 min | **~5 h 25 min** |
| Peak RAM ("used" / anonymous) | **3,396 / 902 MB** | 7,982 / 5,051 MB |
| Generated so far | 15.8 GiB (70,178 thumbnails) | 6.2 GiB (18,494 thumbnails) |
| Database | **0.32 GiB** | 0.89 GiB |

Latency at 100,000 (p50 / p95 ms, warm, 200 requests each):

| Question | Pocket | Immich |
| --- | --- | --- |
| Timeline months | 606.8 / 737.6 | **52.4 / 75.9** |
| One month's photos | 19.5 / 357.5 | **11.8 / 18.0** |
| First screen of a month (120) | **8.0** / 342.6 | 18.6 / **30.2** |
| Place search (text) | 32.9 / 378.0 | **24.3 / 34.9** |
| Smart search (100 best) | 734.7 / 1134.1 | **413.0 / 531.8** |

How to read this:

- **Both were measured under load.** Pocket still had 30,000 thumbnails and 34,000 smart-search jobs queued
  (its "idle" CPU in the raw JSON is 494 % of a core, so it was not idle). Immich had 81,000 thumbnails queued.
  Pocket's p95 of about 350 ms on every question, against a p50 of 8–33 ms, is most likely that load (one SQLite
  writer and three vips jobs on the same disk); it was not rechecked on an idle stack. The p50 is the better guide.
- **The timeline month list does not scale.** 607 ms at the p50, 12 times Immich's. It grew 13-fold from 18,837 to
  100,000 photos (Immich's grew 5-fold). It is asked on every page load. This is the first thing to fix.
- **Smart search does not scale as well.** 735 ms against 413 ms. Pocket compares the query with every vector;
  Immich uses a vector index (VectorChord).
- **The watched folder is the wrong tool for a big import.** It took 5 h 47 min to take in 100,000 files, about
  5 a second, while S18's 18,850 took 35 min (9 a second). It re-reads the whole folder every 10 s (see "Idle after a
  restart"), so it likely slows as the folder grows. A bulk import path is needed for libraries this size.
- **Pocket is still lighter**: under half of Immich's peak memory, a third of its database.

## S100 after the fixes (2026-12-09)

The same partial run (2 GB, Immich's job counts, 60 min of processing after the catalog was full) with a build of
branch `speed-100k` (`photosbench/pocket-photos:speed`, 0.24.1 plus the fixes below). Raw:
`benchmark-raw/pocket-s100-v2.json`. The set was generated again with the same script and seed (11,755 sources now,
against 11,748: the library had grown by seven photos), so it is the same kind of set, not the same bytes.

What was slow, and what changed:

| Cause | Fix |
| --- | --- |
| The month list counted every photo on each page load (122 ms at 100k, in process) | Kept in memory until the catalog changes; a change recounts only the months it touched (`native_rev`, `native_rev_log`, kept by triggers) |
| A place filter walked the whole timeline | Index on (owner, city, date) |
| Smart search asked the catalog for every visible photo, then ranked in a float loop | The visible photos kept like the month list; ranking in exact integer sums over up to 4 cores |
| A worker found its next job by reading and sorting every queued job of its kind (6 ms at 33,000 queued, on the writer) | Index on (kind, state, id) |
| Reading a photo's metadata looked for its Live Photo half by file name with a LIKE over every photo of the person (34 ms), and for a motion photo's video with no index (18 ms), on the writer | Indexes on lower(name) and derived_from |
| The watched folder asked the catalog about every file it had taken, every 10 s, on the writer | It remembers what it took; takes 4 files at a time |
| Uploads held the ingest lock through their syncs and commit | Held only while the original is placed |

| | Pocket, first build | Pocket, after the fixes | Immich |
| --- | --- | --- | --- |
| Import → every file in the catalog | 5 h 47 min | **12 min 31 s** | 30 s (paths only) |
| Import → every file with its metadata | 5 h 47 min | **25 min** (1,511 s) | 32 min (1,940 s) |
| Thumbnails / smart search a minute while processing | 213 / 124 | 237 / 236 | **308 / 308** |
| Browsable, extrapolated from that rate | ~8 h 20 min | ~7 h 04 min | **~5 h 25 min** |
| Peak RAM ("used" / anonymous) | 3,396 / 902 MB | 3,698 / 912 MB | 7,982 / 5,051 MB |
| Database | 0.32 GiB | **0.23 GiB** | 0.89 GiB |

Latency at 100,000 (p50 / p95 ms, API token / key, measured with the queues still busy as before):

| Question | Pocket, first build | Pocket, after the fixes | Immich |
| --- | --- | --- | --- |
| Timeline months | 606.8 / 737.6 | **0.6 / 2.5** | 52.4 / 75.9 |
| One month's photos | 19.5 / 357.5 | 12.3 / 103.7 | **11.8 / 18.0** |
| First screen of a month (120) | 8.0 / 342.6 | **3.0 / 4.4** | 18.6 / 30.2 |
| Place search (text) | 32.9 / 378.0 | **15.8 / 23.3** | 24.3 / 34.9 |
| Place filter (Pocket) | 48.5 / 375.7 | 2.8 / 4.1 | – |
| Smart search (100 best) | 734.7 / 1134.1 | **343.4** / 571.8 | 413.0 / **531.8** |

On a quiet machine (`TestScaleLatency`, in process, 100,000 photos with 512-number vectors): month list 0.1 ms
(0.8 ms right after a change), month 5.6 ms, first screen 2 ms, place filter 12 ms, smart search 47 ms (125 ms right
after a change). The 343 ms above is smart search while three vips jobs and the ML add-on had the CPU.

What is still behind Immich: **processing speed**. Pocket's ML add-on spent 0.62 CPU-seconds a photo (faces run on
the CPU), Immich's 0.23 (faces on the iGPU); with thumbnails and faces sharing the CPU, Pocket processes about a
quarter fewer photos a minute. Moving faces to the iGPU is a change to the ML add-on (`pocket-photos-ml`).

## The live server (extra data point)

The live containers, read-only from cgroup for 5 minutes on 2026-12-08 at about 12:00, as they are (not idle by
design: phone backups may run). Immich (server, ML, Postgres, Redis): **984 MB** "used" plus about 930 MB
swapped out. Pocket Photos (on Immich, no library of its own): 14 MB. Raw: `benchmark-raw/live-idle.json`.

## What was not measured, and why

- **S100 to the end, on either system.** The first night's runs stopped on the root-disk guard (other work on the
  box had filled `/`; the bench writes nothing there). They were rerun on 2026-12-08/09 as partial runs (above). A
  full S100 run would take most of a day per system and tell us mostly what the rates already show.
- **Idle after a restart, at 2 GB and at 100k.** Not run for lack of time; the 512 MB S18 number (249 MB) is the
  fair idle figure for the deployed setup.
- **The S100 times extrapolated from S18** in the first draft are superseded by the S100 rates above (Pocket
  ~8 h 20 min, Immich ~5 h 25 min to browsable at 100k).

## What is and isn't comparable

- **Copying.** Pocket copies the originals (77 GiB more disk, and the read and hash are in its time and CPU).
  Immich's external library does not. With Immich's normal upload it would copy too. Pocket's numbers carry that
  cost.
- **Faces.** Different models: Pocket uses YuNet + SFace (37 MB, CPU), Immich buffalo_l (on the iGPU). Smart
  search is the same CLIP ViT-B/32 on both (iGPU). The ML work is therefore not the same work.
- **Video.** Different encoder settings (above). Immich left 183 more videos as they were (already playable).
  Video is most of the generated disk on both.
- **Concurrency.** As deployed, Pocket runs one job of each kind under 512 MB; Immich runs several and has no limit.
  This is the main reason Pocket is slower to import at 512 MB; at 2 GB with Immich's job counts it is faster
  (above).
- **Two runs, one after the other**, on a shared box with other services and some swapping. Pocket ran 13:04–17:46,
  Immich 17:47–22:08. Both read the same NFS share.
- **The 512 MB app sat at its limit** during the import ("used" 512 MB, of which 468 MB anonymous at most, the
  rest page cache) and swapped up to 142 MB. It never failed a job: 0 failed of 18,837.
- **Immich's script stopped early.** The poller's first "browsable" rule waited for thumbnails of the hidden Live
  Photo videos, which Immich never makes. Releasing it ended that run's script after the import. Immich's
  milestones were recomputed from the raw counts with the corrected rule (`analyze.py` does this for every run).
  Its "idle right after the import" comes from the original run's samples (5–10 min after its last job at 20:58).
  Its latency, disk and idle-after-restart were measured on the same stack, restarted at 22:09. The bench
  driver briefly started the S100 stack under the same container names; it was stopped within seconds and its data
  removed. Immich's S18 data was not touched.

## Verdict

- **Lighter: yes, clearly.**
  - Peak memory: 2.0 GB against 11.9 GB ("used"), or 1.2 GB against 4.5 GB counting only process memory.
  - Idle memory after a restart: 249 MB against 1,275 MB.
  - Database: 0.10 GiB against 0.46 GiB.
  - ML models: 1.2 GiB against 2.9 GiB.
  - Generated files: 11 % less.
  - Idle CPU: about the same once the watched folder is gone (1.9 % against 2.4 % of a core).
- **Faster to import: not at 512 MB, yes at 2 GB.** At 512 MB, Pocket becomes browsable 35 % later than Immich.
  With 2 GB and Immich's job counts it is browsable in 1 h 32 min, 40 % sooner than Immich, at a third of its peak
  memory. Videos finish later in both setups. CPU time is about the same, copy included.
  **Recommendation: give the app 2 GB, or set `NATIVE_*_WORKERS`, for a big first import.**
- **Faster to browse: mixed.**
  - Pocket is faster on the first screen of a month: 2.6 ms against 6.5 ms.
  - The month page is about the same: 6.7 ms against 5.0 ms.
  - Smart search is the same: about 80 ms.
  - Immich is faster on the timeline month list (10 ms against 47 ms) and on a place search (6 ms against 12 ms at p50).
  - Pocket's timeline month list is the one clear thing to improve: it is 4–5 times slower than Immich's, and it
    is asked on every page load.
- **At 100,000 photos: yes for browsing and import, not yet for processing.** After the fixes the catalog with
  metadata is ready in 25 min (Immich 32), the timeline answers in 0.6 ms (Immich 52) and smart search in 343 ms
  (Immich 413), at under half of Immich's memory. Thumbnails and ML run about a quarter slower than Immich's
  (faces on the CPU), so a 100,000-photo library is fully processed in ~7 h against ~5.5 h.

## Rerun

See [scripts/bench/README.md](../scripts/bench/README.md). In short: `scripts/bench/run-all.sh` (detached), then
`scripts/bench/table.py docs/benchmark-raw s18 s100` (the `-w` runs: copy them to `pocket-SET.json` in a scratch folder first).
