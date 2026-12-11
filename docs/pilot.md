# Pilot: the Pocket library in daily use, Immich beside it

The last step before Immich is turned off (plan phase 6). The install runs on the Pocket library for
**2–4 weeks** while Immich keeps running beside it with everything it had. At the end a go/no-go checklist decides:
**go** turns Immich off; **no-go** moves back (`move back`, within `MOVE_KEEP_DAYS`), bringing along what arrived
during the pilot.

## How it runs

| | During the pilot |
| --- | --- |
| Library people use | the Pocket library (`native`), switched with `pocket-photos move` ([moving.md](moving.md)) |
| Where its originals are | `/disks/immich/pocket-library`: on the NAS beside Immich's own folders, **hard-linked** (no extra space) |
| Immich | keeps running untouched with the library as of the switch: the comparison (immich.bjelke.org) and the way back |
| Phone backup | the Pocket Photos iPhone app (inbox) into the Pocket library. Immich's phone app stays off (it was not in use): what still reaches Immich is listed as a late arrival |
| Way back | `pocket-photos move back` within 30 days carries everything added or changed since the switch into Immich |
| Smart search and faces | the ML add-on (`pocket-photos-ml`, built from `ml/` with `VARIANT=openvino`, on the iGPU; `ML_URL` set on the app) |
| Backups | Pocket Backups as before: the catalog (SQLite source, nightly) and Immich's database; the originals are on the NAS, in the weekly offline USB job (`media/photos`, which now holds `pocket-library`). To do: switch the catalog source to the *Pocket Photos* kind (catalog + manifest + key, with a hold) and exclude `pocket-library/derived` from the USB job |
| Daily record | `~/pocket-photos/pilot/pilot-check.sh` (timer, 07:00): one JSON line in `pilot/log.jsonl` — version, health, memory of both stacks, photos on both sides, phone uploads in the last day, queued and failed jobs |

Why one install switched rather than a second Pocket Photos beside the first: the iPhone app backs up to one
server, the move already keeps Immich untouched for 30 days and carries the pilot's photos back, and a second
install would need its own public address and sign-in.

## Go/no-go

All of these, at the end of the pilot:

| # | Check | How |
| --- | --- | --- |
| 1 | Phases 1–2 of the plan done (backup correctness, search correctness) | done 2026-12-08/09 (0.20–0.25) |
| 2 | Restore rehearsal on the real library passes | `~/pocket-photos/pilot/restore-rehearsal.sh`: below |
| 3 | The benchmark favours the Pocket library | [benchmark.md](benchmark.md): below |
| 4 | Every phone photo of the pilot is in the library, once | the iPhone's Photos count for the period against the library's; no duplicates in Utilities → Duplicates |
| 5 | A backup taken during the pilot restores | `restore-verify` on the backup copy: every original and sidecar matches |
| 6 | Nothing failed for good | `native_jobs_failed` is 0 in `pilot/log.jsonl` (or each failure explained) |
| 7 | Daily use is no worse | the owner's list of what was missed in Immich, each item fixed or accepted |
| 8 | Memory stays lighter | `pocket_mem_mib` (app + ML add-on) under `immich_mem_mib` on every day |

**Go:** turn Immich off (stop its four containers; keep its database dump and folders until the keep period ends,
then remove only Immich's own folders: `library`, `upload`, `thumbs`, `encoded-video`, `profile`, `backups` —
not `pocket-library`). **No-go:** `pocket-photos move back`, write down why, and fix it before another pilot.

## Started

- 2026-12-10 04:20: ML add-on up; `move start -to native -dir /disks/immich/pocket-library`: 18,865 originals, 16,975
  hard-linked and 1,890 copied, all SHA-1 checked, 55 min.
- The first report said *counts don't match*: people 460 against 400, faces 6,384 against 4,784. The ML add-on had
  already found faces in the new library while it was copied; the check treated more as a mismatch. Fixed in
  0.27.1 (more faces or unnamed people is not a loss, fewer is; named people must match).
- 05:16 top-up and full re-check: 18,866 originals, every count matched (people 462, faces 6,533 found by the
  add-on; named people 4 = 4), the same 7 exceptions, accepted.
- **05:45 switched to the Pocket library.** Keep period (move back) until 2027-01-09 04:45 UTC. Timeline and smart
  search answered through the app right after; 22,774 jobs (thumbnails, videos, text) queued to catch up.
- Check-ins: 2026-12-11 (day 1), 2026-12-24 (two-week review), 2027-01-06 (go/no-go, before the keep period ends).

## Before the pilot (2026-12-09)

### Check 2: restore rehearsal on the real library

**Passed** (2026-12-09, 0.26.1, `~/pocket-photos/pilot/restore-rehearsal.sh`, offline in throwaway containers;
the live app was not touched):

1. The live catalog was snapshotted and the whole Immich library copied into a Pocket library of its own (dry-run
   move, originals read from the NAS read-only): **18,863 originals, 82.97 GB, 13 min 45 s, every SHA-1 checked**.
   Counts matched Immich on every line (14,131 images, 4,732 videos, 3,975 Live Photo pairs, 245 in the trash,
   11 albums with 963 photos, 50 stacks, 400 people, 4,784 faces). The 7 exceptions are the known ones: 5 stacks
   Immich left with one photo, 2,960 faces on nobody, 1 hidden Live Photo video with no picture.
2. `backup-begin` on that library (catalog, manifest, a hold), the originals copied as a backup program would
   (149 s), `backup-end`.
3. `restore` from that backup alone onto an empty install: **18,863 of 18,863 originals matched their SHA-1**,
   no problems (117 s).

### Check 3: the benchmark

On the real library the Pocket library is clearly lighter (idle 249 MB against 1,275 MB; peak 2.0 GB against
11.9 GB), browsable sooner with 2 GB (1 h 32 min against 2 h 32 min; the live app has 2 GB), and as fast to browse
and search; at 100,000 photos it browses faster and processes about a quarter slower (faces on the CPU at the time;
0.26.0 moved faces to the iGPU). **Favours the Pocket library.**

## The Immich driver after the pilot

Proposed, decided at go/no-go: during the pilot it is the way back (`move back` needs it). After a go and the
end of the keep period, freeze it as **import and move only** (reading an Immich library to move it in, and
`immich-external` for people who keep their own Immich), with no new browsing features.
