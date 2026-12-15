# The Pocket library (native driver, beta)

`LIBRARY_DRIVER=native` keeps photos in Pocket Photos itself: no Immich. Originals are files on disk, the catalog is in the app's own SQLite database.

## What it does

| | |
| --- | --- |
| Storage | `LIBRARY_DIR/originals/<user>/YYYY/MM/<name>`, the file exactly as it came (never re-encoded), with its sidecars (`.aae`, `.xmp`) beside it under the same name. Thumbnails, previews and encoded videos in `LIBRARY_DIR/derived/`; they can always be made again. |
| External libraries | Admin-configured read-in-place folders (`native_external_libs`, Settings → Your photo library): indexes existing mounted NAS/host folders without copying originals. Files on disk are never modified or deleted by Pocket Photos; rescans skip unchanged files and prune deleted ones from the catalog. |
| Catalog | Tables `native_assets`, `native_search` (FTS5, migration 0005), `native_albums`, `native_album_members`, `native_album_assets`, `native_stacks`, `native_people`, `native_faces`, `native_edits`, `native_jobs` (migration 0004), plus the ID map `library_ids`. One writer connection and a read-only pool of four. |
| Uploads | Written to a temporary file while its SHA-1 is worked out, flushed to disk, then placed and recorded in one transaction. A cut-off upload leaves nothing. The same file twice (per person) is one photo: the second upload answers `duplicate` with the first one's ID. An upload that carries a published Pocket ID keeps it (an alias). |
| Jobs | Metadata (exiftool), thumbnails (libvips: a WebP of 400 px on the short side, at most 1000 px long, so a grid tile is sharp on phones and Retina screens; 1440 px JPEG preview, full size on demand; thumbnails of the older 250 px kind are made again once in the background from the previews), video (ffprobe: a video plays as it is only when it is 8-bit H.264 in MP4 with AAC or MP3 sound (or none) and its index first; an H.264 video that falls short — PCM sound from an iPhone or a camera, AC-3, the index at the end — is *remuxed*: the picture copied as it is, the sound made AAC, the index put first, in a second; anything else is transcoded to H.264 720p, and HDR (HLG or PQ, iPhone and Pixel 10-bit) is tone-mapped to SDR, in software, for the copy and the video's pictures alike, so it doesn't look washed out). Each job is retried up to five times with a pause; jobs left running by a restart start again; every hour a catch-up remakes anything missing. Workers are sized from the memory limit. |
| Formats | JPEG, PNG, GIF, WebP, HEIC/HEIF, AVIF, JPEG XL, TIFF, RAW (DNG, CR2/CR3, NEF, ARW, PEF, ORF, RW2, RAF, SRW, NRW: the embedded JPEG, or LibRaw when it is too small), MOV/MP4/M4V/3GP/AVI/MKV/WebM. |
| Live Photos | Paired by Apple's ContentIdentifier, else by the same name, a video of at most 6 s and taken within 3 s. The video is hidden behind the photo. |
| Motion photos | Google/Samsung, by what the XMP says first (Motion Photo `Container:Directory` item lengths and padding, else the older `MicroVideoOffset`), else by looking (a trailing MP4 in a JPEG, an `mpvd` box in a HEIC): the clip is cut out into `derived/` and paired like a Live Photo. |
| Trash | Photos stay in the trash `TRASH_DAYS` days; emptying it removes the files. |
| Place names | Offline: the nearest town of at least 1,000 people within 60 km (a big town counts as a few km nearer than a village), its region and country, from GeoNames `cities1000` embedded in the app (`internal/geonames`, ~2.5 MB, rebuilt with `scripts/geonames-build.py`). Nothing is sent anywhere. A place name that came with a moved photo is kept. |
| Search | Metadata search over an SQLite FTS5 index (migration 0005, kept current by triggers): file name, place, camera, description, the albums a photo is in and the names of the people on it. Every word must match, each as the start of a word, accents ignored ("zurich" finds Zürich). A smart search without the ML add-on (or while it is away) is this search; with it, see [ml.md](ml.md). `order: random` picks at random. |
| Sharing | An album is shared with other people of the install as editor or viewer (`native_album_members`); members see its photos and originals, the photos stay their owner's. **Partner sharing** (`native_partners`) shares your whole library (excluding archived, locked and trashed items) read-only with another household member, who can browse it separately or merge it into their main timeline. **Shared links** (an album or chosen photos, for anyone with the link) always expire, at most a year on, can be revoked at once, and album links can optionally accept guest uploads: see [sharing.md](sharing.md). |
| Locked folder | PIN-protected vault (`native_vault_pins`, `locked=1` on `native_assets`): locked photos are hidden from timeline, search, albums, memories, map, people, duplicates, partner sharing and public links, and can only be viewed or unlocked with a signed HttpOnly vault cookie (`pp_vault`). |
| Edits | The viewer's reversible edits (crop, rotate 90/180/270, mirror, and brightness/contrast/saturation adjustments) are instructions in `native_edits` (`live=1`); the photo's pictures are made again from the original with them applied (`thumbs/…/<id>-{thumbnail,preview,fullsize}-edited.*`, sRGB, no metadata), beside the unedited ones. The original is never touched. The timeline, viewer and shared links show the edited pictures and the edited size; faces, the ML add-on and `?edited=false` use the unedited ones. Undo deletes the row and the edited pictures. After a restore (pictures aren't in backups) they are made again from the edits when first asked for. `GET …/edits` also gives the original's size (crops are measured on it). Needs `vips` and `vipsheader` (in the image). |
| Moving in | `pocket-photos move -to native -dry-run` copies an Immich library into a Pocket library of its own and checks it: see [moving.md](moving.md). |

Features (`/api/v1/photos/features`): stacks, memories, map, trash and phone backup are `ok`; smart search, faces and text in photos (OCR) come with the ML add-on ([ml.md](ml.md)): `needs_addon` without it or switched off, `unavailable` while it doesn't answer, `ok` otherwise; shared links are `ok` with the server's secret key and an address (`BASE_URL` or `SHARE_URL`), else `unsupported`; reversible viewer edits are `ok` with libvips, else `unavailable`.

Settings → Pocket library shows the counts, jobs waiting and failed, and disk use (`GET /api/v1/library/status`).

## Tools

The image carries `vips-tools` + `vips-heif`, `exiftool`, `ffmpeg` and `libraw-tools`. Without them (a bare binary) thumbnails fall back to Go's decoders (JPEG, PNG, GIF only) and videos are served as they are.

`make test-native` runs the Go tests in a container with all the tools.

## Backups

See [backups.md](backups.md): a backup is one point in time, and deletions wait while it runs.

## Test set

`scripts/native-testset.sh` sends a folder of files through the phone inbox (each twice, plus one cut-off upload) and waits for the jobs; `scripts/native-backup-rehearsal.py` takes a backup while uploads and trash emptying run, then restores it into a new container and checks every checksum. The files themselves are private and not in the repository.
