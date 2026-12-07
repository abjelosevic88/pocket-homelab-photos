# Moving a library between drivers

The mover (`internal/mover`) copies a person's library from one driver to another through the library interfaces: the source is read whole (`library.Exporter`), the target takes it in with everything kept (`library.Importer`). It never changes the source. Every public ID stays the same, so `?photo=` links, `pocket://` addresses, stored thumbnail URLs, Core attachments and Photo Lab references keep working.

Today it moves **Immich → the Pocket library**, as a **dry run**: into a Pocket library of its own, then checked. Switching an install (pausing writes, a final sync, the cutover, the other direction) comes with the full mover.

## A dry run

```sh
pocket-photos move -to native -dry-run -target DIR \
  [-users a@example.com,b@example.com] [-originals-from /data=/immich] [-workers 4] [-verify=true] [-report DIR/report.json]
```

- `-target` is a new folder: `photos.db` (a fresh catalog with the install's people) and `library/`. It refuses the install's own `DATA_DIR`.
- The library is read with each person's own connection, as the running app reads it (a stored key, the bundled account, or the key Pocket Core hands out).
- `-originals-from` maps where Immich keeps originals inside its container to where this machine sees them (`/data` → the Immich `UPLOAD_LOCATION` mounted at `/immich`). Then originals are read from disk (hard-linked when on the same disk), else through Immich's API.
- Every original's SHA-1 is checked against Immich's while it is copied, and read back from the copy afterwards (`-verify`).
- A run can be repeated or resumed: what is there already is skipped.

### What is carried

| Data | Into the Pocket library |
| --- | --- |
| Photos and videos, with their IDs | Copied (or hard-linked), SHA-1 checked; date as on the clock and the moment, size, GPS, place name, camera, description, rating |
| Favourites, archive, trash (with when) | Kept |
| Live Photos | The picture and its moving part, paired; the moving part hidden |
| Albums | With their IDs, names, descriptions, photos and the people they are shared with (roles kept; by email) |
| Stacks | With their IDs and top photo |
| People | With their IDs, names, birth dates, hidden or not; their face boxes on each photo (the ML add-on rebuilds the faces' vectors) |
| Viewer edits | Not yet: listed as exceptions (the original moves) |
| Shared links | Not yet (the Pocket library has none): listed as exceptions |
| Memories | Made again by the Pocket library |
| Locked folder | Not read (needs the person's PIN): listed |

### The report

One per person: the source and the target counted the same way (`assets, images, videos, live_parts, live_pairs, archived, trashed, favorites, located, albums, album_photos, album_members, stacks, stack_photos, people, named_people, faces`), `matches` and what differs, how many were copied, linked, skipped, verified, and every **exception** with its reason.

`TestLiveImmich` moves a library with a shared album, a stack, favourites, archive and trash from a live Immich and checks the report matches and a second run skips everything.

### The owner's library (2026-12-07)

The first dry run on a copy of the owner's library: see the phase report in the panel plan "Pocket Photos: Immich or built-in library driver" (phase 4) for the numbers and exceptions.
