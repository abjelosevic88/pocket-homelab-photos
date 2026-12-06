# The Pocket library (native driver, beta)

`LIBRARY_DRIVER=native` keeps photos in Pocket Photos itself: no Immich. Originals are files on disk, the catalog is in the app's own SQLite database.

## What it does

| | |
| --- | --- |
| Storage | `LIBRARY_DIR/originals/<user>/YYYY/MM/<name>`, the file exactly as it came (never re-encoded). Thumbnails, previews and encoded videos in `LIBRARY_DIR/derived/`; they can always be made again. |
| Catalog | Tables `native_assets`, `native_albums`, `native_album_members`, `native_album_assets`, `native_stacks`, `native_people`, `native_faces`, `native_edits`, `native_jobs` (migration 0004), plus the ID map `library_ids`. One writer connection and a read-only pool of four. |
| Uploads | Written to a temporary file while its SHA-1 is worked out, flushed to disk, then placed and recorded in one transaction. A cut-off upload leaves nothing. The same file twice (per person) is one photo: the second upload answers `duplicate` with the first one's ID. An upload that carries a published Pocket ID keeps it (an alias). |
| Jobs | Metadata (exiftool), thumbnails (libvips: 250 px WebP, 1440 px JPEG preview, full size on demand), video (ffprobe; ffmpeg to H.264 720p when a browser can't play it). Each job is retried up to five times with a pause; jobs left running by a restart start again; every hour a catch-up remakes anything missing. Workers are sized from the memory limit. |
| Formats | JPEG, PNG, GIF, WebP, HEIC/HEIF, AVIF, JPEG XL, TIFF, RAW (DNG, CR2/CR3, NEF, ARW, PEF, ORF, RW2, RAF, SRW, NRW: the embedded JPEG, or LibRaw when it is too small), MOV/MP4/M4V/3GP/AVI/MKV/WebM. |
| Live Photos | Paired by Apple's ContentIdentifier, else by the same name, a video of at most 6 s and taken within 3 s. The video is hidden behind the photo. |
| Motion photos | Google/Samsung (`MVIMG_`, `MicroVideoOffset`, a trailing MP4 in a JPEG, an `mpvd` box in a HEIC): the clip is cut out into `derived/` and paired like a Live Photo. |
| Trash | Photos stay in the trash `TRASH_DAYS` days; emptying it removes the files. |

Features (`/api/v1/photos/features`): stacks, memories, map, trash and phone backup are `ok`; smart search, faces and text in photos (OCR) `needs_addon`; shared links and reversible viewer edits are `unsupported` for now (Photo Lab's edits work).

Settings → Pocket library shows the counts, jobs waiting and failed, and disk use (`GET /api/v1/library/status`).

## Tools

The image carries `vips-tools` + `vips-heif`, `exiftool`, `ffmpeg` and `libraw-tools`. Without them (a bare binary) thumbnails fall back to Go's decoders (JPEG, PNG, GIF only) and videos are served as they are.

`make test-native` runs the Go tests in a container with all the tools.

## Backups

See [backups.md](backups.md): a backup is one point in time, and deletions wait while it runs.

## Test set

`scripts/native-testset.sh` sends a folder of files through the phone inbox (each twice, plus one cut-off upload) and waits for the jobs; `scripts/native-backup-rehearsal.py` takes a backup while uploads and trash emptying run, then restores it into a new container and checks every checksum. The files themselves are private and not in the repository.
