# The library contract and its drivers

Pocket Photos and every Pocket app that uses photos talk to **Pocket's own contract**, `photos/v1`, under `/api/v1/photos`. Where the library lives is a *driver* behind it. There are three drivers: two are Immich, one is Pocket's own library (beta):

| `LIBRARY_DRIVER` | What it is | Default when unset |
| --- | --- | --- |
| `immich-bundled` | The Immich that ships with Pocket Photos; everyone gets their own Immich account and key from the app | when `IMMICH_BUNDLED` is set (an existing bundled install stays bundled) |
| `immich-external` | An Immich you run; people connect with an API key or their email and password, or Pocket Core hands out the key | otherwise (an existing external install stays external) |
| `native` | Pocket's own library (beta, 0.13.0): originals on disk, catalog in the app's SQLite, see [native-library.md](native-library.md) | never chosen by itself; set it on a new install |

Each person still reaches the library in one of three ways: an API key they saved, an Immich password session, or a key Pocket Core gives (`services: immich`). The bundled driver adds a fourth: an account the app made for them. The Core manifest asks Core for Immich keys only while the driver is an Immich one. A driver change has Core read the manifest again at once.

The types and paths are in Pocket Core's SDK, `sdk/photos.go` (copied into `third_party/pocket-core`). Inside the app, `internal/library` is the driver seam (the `Library` interface) and `internal/library/immich` is the Immich driver. It is the only code that reads Immich JSON, and it translates Immich's shapes to Pocket's at its edge.

## Routes

| Route | Purpose |
| --- | --- |
| `GET /api/v1/photos/features` | `{contract, driver, features}`: for each feature (`smart_search`, `faces`, `ocr`, `memories`, `map`, `shared_links`, `viewer_edits`, `stacks`, `phone_backup`, `trash`), `ok`, `needs_addon`, `unavailable` or `unsupported`, with a reason. It is checked live: Immich's own feature list is read at most once a minute. The UI hides and greys out what isn't `ok`. |
| `POST /api/v1/photos/search` | A `PhotoQuery` (`text`, `match` smart\|metadata\|filename\|ocr, `kind`, `favorite`, `archived`, `trashed`, `album_id`, `person_id`, `city`, `from`, `until`, `before`, `sort`, `order` desc\|asc\|random, `cursor`, `limit`, `details`) → `{items, next}`. `order: "random"` is a pick of `limit` photos at random (no `next`; Immich: `search/random`). Without smart search a smart search is a metadata search: in the Pocket library its SQLite FTS5 index (file name, place, camera, description, album names, people's names, every word as a prefix); on Immich, file names (when Immich's ML is switched off or doesn't answer). Search, Day, Attach and Photo Lab ask for `smart`, so they keep working without ML. |
| `GET /api/v1/photos/timeline` | `[{date, count}]` month by month (the same filters as query parameters) |
| `GET /api/v1/photos/stats`, `/map`, `/memories` | Counts, map markers, memories (`?on=YYYY-MM-DD`) |
| `GET/PATCH /api/v1/photos/assets/{id}` | One photo or video; change favourite, archived, rating, description, date |
| `PATCH /api/v1/photos/assets`, `POST …/trash`, `POST …/restore` | Several at once: `{ids, …}` |
| `POST /api/v1/photos/assets` | Upload, multipart: the text fields `taken` and `modified` first, then `file`. `201 {id}` when added, `200 {id, duplicate: true}` when the library already had it. |
| `GET /api/v1/photos/assets/{id}/thumbnail?size=thumbnail\|preview\|fullsize` | A JPEG or WebP the browser can show, also for HEIC and RAW originals |
| `GET /api/v1/photos/assets/{id}/original`, `/video` | The original, the playable video; byte ranges kept |
| `GET /api/v1/photos/assets/{id}/video/state` | `{state: "ready" \| "preparing" \| "failed", error?}`: whether the video plays in a browser yet. Until the Pocket library has made a playable copy (HEVC, HDR, QuickTime), `/video` is the original, which many browsers refuse; a player asks this when the video didn't play, and asking puts that video first in the queue. An Immich library always answers `ready` |
| `GET/PUT/DELETE /api/v1/photos/assets/{id}/edits` | Non-destructive edits (`crop`, `rotate`, `mirror`), applied in order. `GET` answers `{edits, width, height}`: the original's size, which crops are measured on (an edited photo's own `width`/`height` are the edited ones). The Pocket library takes rotations of 90, 180 and 270 degrees |
| `POST /api/v1/photos/assets/check` | `{checksums: [SHA-1 hex]}` (up to 5000) → `{have: {sha1: id}}`: what the library already has (the trash too), so the phone app sends only new files. Immich: `bulk-upload-check`. |
| `POST /api/v1/photos/uploads`, `PUT …/uploads/{id}/{n}`, `GET …/uploads/{id}` | Resumable uploads for big files: announce `{name, size, sha1, taken, path}` → `{id, chunk_size, chunks, received}` (asking again gives the pieces already there, or `{done}` when the library has it); send pieces of `chunk_size` (32 MB); the piece that completes the file has the server check the SHA-1 and add it once (`201`, `X-Photo-ID`). Pieces wait in `DATA_DIR/inbox-spool/chunked/`; unfinished uploads go after a week. |
| `POST /api/v1/photos/stacks` | `{ids, primary_id?}`: stack edited copies on the photo they came from |
| `GET/DELETE /api/v1/photos/stacks/{id}` | A stack `{id, primary_id, ids}`; take it apart (the photos stay) |
| `POST /api/v1/photos/download` | `{ids}` → a zip |
| `/api/v1/photos/albums…` | List, read, create, rename, delete; `POST/DELETE …/{id}/assets {ids}` → `{done, failed}` |
| `PUT /api/v1/photos/albums/{id}/members`, `DELETE …/members?email=` | Share an album with another person of this Pocket Photos `{email, role: editor\|viewer}` (or change their role), take them off; a member can leave on their own. Editors add and remove photos, viewers look. The photos stay their owner's: they don't appear in the member's own library. Immich: `albums/{id}/users`, matched by email. |
| `GET /api/v1/photos/share-people` | The other people of this Pocket Photos (email, name) an album can be shared with |
| `/api/v1/photos/people…` | People (`?hidden=&page=`), one person, their face picture; `PATCH …/{id}` `{"name"}`, `{"hidden"}`, `{"birth_date"}`; `POST …/{id}/merge` `{"ids"}` (their faces go to `{id}`), on both drivers |
| `/api/v1/photos/shared-links…` | Shared links, with the public URL already filled in. The Pocket library needs `expires_at` (at most a year on) and serves the links itself under `/s/` ([sharing.md](sharing.md)) |

Errors are JSON `{error, code}`: `404 not_found`, `501 not_supported` (this library hasn't got that), `503 unavailable` (it is down or refused the key), `409 connection_unavailable` (the person has no library yet). Media answers carry `Content-Security-Policy: sandbox`, `nosniff` and `private, no-cache` with an ETag (a local file's is its write time and size; Immich's are passed through, and `If-None-Match` / `If-Modified-Since` are passed on to it). A 304 is only answered after the library has found the photo for this person. Not `immutable`: a cached picture would outlive a revoked album or a deleted photo, and the `c=` address key isn't always there.

Linked apps reach these with a Core link token:

- `photos:read`: features, timeline, albums, stats, one album, search, one asset, and its thumbnail, original and video.
- `photos:write`: upload and stacks.

Nothing else is open to them (trash, edits, sharing, albums changes stay with the person).

## One test suite for every driver

`internal/library/librarytest` is a single suite both drivers pass, as two people of one install, through the `Library` interface only:

- **Never skipped** (whatever a driver says it lacks): upload (once per person, duplicates, B's library is B's own), ownership (B can't open, read, change, trash or download A's photos), originals (exact bytes, byte ranges) and restore (trash and back, deleted for good).
- **Browsing**: timeline months and paging, asset detail (date as on the clock, camera, GPS, place name, size), favourites, archive, descriptions, an album shared between the two (viewer can't add, editor can, taken off and leaving), stacks (Photo Lab's edit on its original, read, taken apart), the ZIP of originals, statistics, map markers, on this day, random (filters kept), search (file names, place, dates, kinds; the metadata text search and the smart → metadata fallback where the driver has them).
- **Optional features** follow `features`: shared links and viewer edits are made and removed where `ok`, and must answer `not_supported`/`unavailable` where not.

It runs on every `go test` for the Pocket library (`make test-native` with libvips, exiftool and ffmpeg), and against a live pinned Immich in `TestLiveImmich` (`scripts/immich-live/run.sh contract`, nightly and before any Immich update).

## Stable IDs

`library_ids (kind, instance, source_id, pocket_id)` maps a Pocket ID to the ID the library holds, per kind (asset, album, person, stack, link) and per library (`immich:<address>`). With no entry the two are the same, which is true for every photo today, so nothing changes until a library is moved. The Immich driver turns Pocket IDs into Immich's going out and back coming in. The legacy alias does the same for paths, request bodies (`ids`, `assetIds`, `assetId`, `primaryAssetId`, `albumId(s)`, `personId(s)`) and answers. That way a photo keeps the address it was published with (in Notes, Day, Search, Core links, shared URLs) after its library moves.

## Legacy routes (`/api/v1/immich/*`)

On an Immich driver, the old allowlisted proxy stays as it was (with ID translation), so older phone and desktop apps and stored URLs keep working.

On a library that isn't Immich (the native driver, when it comes), only what stored addresses need is served:

- `GET /api/v1/immich/assets/{id}/thumbnail?size=…`: the picture's thumbnail or preview;
- `GET /api/v1/immich/assets/{id}/original`: the original, byte ranges kept.

Each is answered from the person's own library. Every other `/api/v1/immich/*` route answers `410 {"code":"gone"}` and names the new address.

### Who called `/api/v1/immich/*`, and the version that moved

| App | What it used | Now uses | Moved in |
| --- | --- | --- | --- |
| Pocket Photos (web) | ~30 calls: search, timeline, albums, people, memories, map, edits, sharing, uploads | the `photos` client in `web/src/lib/api.ts` | 0.12.0 |
| Pocket Search, Day, Hub | thumbnail URLs Photos put in its capability answers | the same routes; thumbnails are now `/api/v1/photos/assets/{id}/thumbnail` | 0.12.0 (Photos side, no change in them) |
| Pocket Photo Lab | search (metadata, smart), one asset, thumbnail/original, upload, stacks | search, thumbnail `preview`/`fullsize` (HEIC), upload `file`, stacks `{ids}` | 0.4.0 |
| Rooms, Puzzlecraft, Math, Slides | search, thumbnails | search, thumbnails | 0.3.2 |
| Forum, Capsule, Karaoke, Game Builder | search, thumbnails, albums (Karaoke, Game Builder) | search, thumbnails, albums | 0.2.2 |
| Cameras | upload | upload | 0.4.2 |
| Pocket AI | a test fixture only | — | — |

### The minimum versions a native library needs

Before switching a box to `LIBRARY_DRIVER=native`, these apps must be at least:

| App | Minimum version |
| --- | --- |
| Pocket Photos | 0.12.0 |
| Pocket Photo Lab | 0.4.0 |
| Pocket Rooms, Puzzlecraft, Math, Slides | 0.3.2 |
| Pocket Forum, Capsule, Karaoke, Game Builder | 0.2.2 |
| Pocket Cameras | 0.4.2 |

Older versions of these apps keep working on the Immich drivers.

The phone and desktop apps (Pocket Homelab, Immich's own app) talk to Immich directly at its own address, not through these routes, so they are unaffected by the driver seam. Native has its own phone backup: the WebDAV inbox ([phone-backup.md](phone-backup.md)).

## How photos reach the library today (inventory, 2026-12-06)

From Immich's own records on the home server (one person's library: about 13,700 photos and 4,700 videos, none in external libraries, no duplicate checksums):

| Way in | What it is | Share |
| --- | --- | --- |
| **Immich's phone app** (backup) | The iPhone app (3.4.2, signed in, last seen today) uploads the camera roll straight to Immich at its own address, not through Pocket Photos | almost everything new: ~1,350 of ~1,380 items since August are iPhone camera-roll names |
| **immich-go** (a one-time Google Takeout import, July 2026) | an API key, straight to Immich | the ~17,000 items of the July 2026 move |
| **Pocket Photos' browser upload** | `POST /api/v1/photos/assets` (was `/immich/assets`) | a handful |
| **Imports from Pocket Files, Pocket Documents and clouds** (Google Photos/Drive, OneDrive, Dropbox) | Pocket Photos streams the original through the driver's `Upload` | a handful |
| **Pocket Photo Lab** (edited copies, stacked) and **Pocket Cameras** (event pictures) | the contract's upload | none so far on this server |
| Other API keys (Raycast, Nextcloud, AdventureLog) | read access for those apps | — |

So for a native library, the phone backup (feature `phone_backup`) is the way in that matters. Everything that goes through Pocket Photos already uses the driver.
