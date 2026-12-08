# Moving the library: the Pocket library ⇄ Immich

An install keeps its photos in one place: **the Pocket library** (`native`), **the Immich installed with Pocket
Photos** (`immich-bundled`) or **an Immich you run** (`immich-external`). Settings → Your photo library → *Where the
library lives* (admins) moves the whole install, everyone at once, in either direction, with nothing lost silently.
Moving between two Immich servers is not a library move (connect the other Immich instead).

## Which to choose

| | Pocket library | Immich installed with Photos | Your own Immich |
| --- | --- | --- | --- |
| Containers | none besides Photos | four more (server, ML, Postgres, Redis), ~2–4 GB memory | none here |
| Phone backup | Pocket Photos app, or any WebDAV app (PhotoSync, FolderSync) | Immich's phone app, or WebDAV | Immich's phone app, or WebDAV |
| Faces, smart search, text in photos | names and boxes carried over; the ML add-on reads them again and finds new ones ([ml.md](ml.md)) | Immich's machine learning | Immich's machine learning |
| Shared links | yes | yes | yes |
| Backups | Pocket Backups takes the whole library at one point | Photos folder + Immich's database | you back that Immich up |
| Upgrades | with Pocket Photos | Immich pinned and tested with each release | any version; tested range shown |

New installs start on the Pocket library (the compose file without a profile; Pocket Core's installer and the
Pocket Box installer ask). An install that already has people keeps the library it has: `LIBRARY_DRIVER` or the
compose `immich` profile only decide a fresh one, and once an install has moved in Settings, that choice wins.

## A move, step by step

1. **Plan.** Pick the other library. Photos shows the size, the free disk the target needs (it refuses to start
   when the disk is short), how long it takes, what carries over and what doesn't, and what blocks the move:
   - *to the Immich installed with Photos:* install the Immich add-on first (one button with Pocket Core 0.64+,
     else `COMPOSE_PROFILES=immich` and `IMMICH_BUNDLED=auto` in `.env`);
   - *to your own Immich:* its address, and a key for every person (or Pocket Core hands them out). An Immich
     version outside the tested range is refused;
   - *to the Pocket library:* pick **which disk** it goes on. Photos lists every writable disk mounted into its
     container, with the free space, or takes a new or empty folder of your own on one of them (any path on those
     disks; not a disk's top or Immich's own folders). It can't take a path on the server outside them: it runs in
     a container and sees only what is mounted into it; to offer another, mount it and restart, e.g.
     `- /mnt/storage/pocket-photos:/disks/storage` (offered as `/disks/storage/pocket-library`). With
     `IMMICH_ORIGINALS` originals are read from Immich's folder instead of downloaded; on a disk that is the same
     mount as Immich's folder they are **hard-linked** ("No extra space"): mount Immich's folder read-write, e.g.
     `- ${UPLOAD_LOCATION}:/disks/immich` with `IMMICH_ORIGINALS=/data=/disks/immich`, and the library goes in
     `pocket-library` inside it. Then, when Immich is removed later, remove only Immich's own folders (`library`,
     `upload`, `thumbs`, `encoded-video`, `profile`, `backups`), not `pocket-library`. The disk is fixed once the
     Pocket library holds photos (it's kept in the database: `library:dir`, which wins over `LIBRARY_DIR`).
2. **Copy.** Everyone keeps using the library. Each person's photos are copied through the library interfaces with
   their own access; every public ID is kept, so links, `pocket://` addresses, stored thumbnail URLs, Core
   attachments and Photo Lab references keep working. Copying again brings only what changed (new, changed,
   deleted), so a big library can be copied days ahead and topped up. Into Immich, Photos waits for Immich's jobs
   (thumbnails, faces) before it checks.
3. **Look at the report.** Per person: the library counted before and after (photos, videos, Live Photos, albums,
   album members, stacks, favourites, archive, trash, named people), checksums confirmed by the target, and every
   **exception** (what couldn't be carried as it was, and why).
4. **Accept** the exceptions (a checkbox). Accepting covers exactly the list you saw: if new kinds of exceptions
   appear at the switch, it stops and asks again.
5. **Switch.** Changes pause for everyone for a few minutes (the app and API answer `503 library_moving`, phone
   uploads are told to retry), the last changes are copied, the counts must match, then the whole install switches
   and checks that photos open for their owners — and not for others. If a check fails it switches back by itself.
6. **Afterwards.** The old library is kept untouched, read-only, for `MOVE_KEEP_DAYS` (30). During that time:
   - **Late arrivals:** photos that still reached the old Immich (its phone app, which Photos can't stop) are
     listed, and *Bring them over* adds them.
   - **Move back:** the same steps the other way; what was added or changed since the switch goes back too.
   After the keep period the old library is yours to remove (the Immich add-on, or `./data/library`).

### What carries over

| | Immich → Pocket library | Pocket library → Immich |
| --- | --- | --- |
| Photos and videos, IDs, dates, places, descriptions, ratings | yes, SHA-1 checked | yes, SHA-1 checked (Immich gives them new IDs inside; Photos keeps the old ones public) |
| Favourites, archive, trash | yes | yes |
| Live Photos | paired | paired |
| Albums, their people and roles | yes | yes |
| Stacks | yes | yes |
| People | names and face boxes | Immich finds faces again; names go back where the boxes match, faces it misses are added by hand (listed) |
| Viewer edits | put back as edits of the Pocket library (the original untouched) | put back as Immich edits |
| Shared links | not carried (listed): made again by hand, with a new address | the ones from before come back |
| Memories, smart search | made again | made again by Immich |

`TestLiveImmichMove` (`scripts/immich-live/run.sh move`) rehearses all of this with two people against a real
Immich, both ways: a shared album, a stack, a Live Photo, a viewer edit, a named person, a shared link, an upload
right before the switch, the phone inbox and a change right after it, a late arrival, then the move back — and old
links and thumbnail URLs open after the round trip.

## From the command line

```sh
docker exec pocket-photos pocket-photos move plan -to native
docker exec pocket-photos pocket-photos move start -to native
docker exec pocket-photos pocket-photos move status      # progress per person
docker exec pocket-photos pocket-photos move report
docker exec pocket-photos pocket-photos move accept
docker exec pocket-photos pocket-photos move switch
docker exec pocket-photos pocket-photos move late -bring  # after the switch
docker exec pocket-photos pocket-photos move back         # within the keep period
```

The commands drive the running app (the same steps as Settings) as its first administrator; `run` copies again,
`cancel` stops a move before the switch. A restart in the middle is safe: a copy picks up where it was, a switch
cut off by a restart leaves the install on the library it had.

## A dry run (changes nothing)

```sh
pocket-photos move -to native -dry-run -target DIR \
  [-users a@example.com,b@example.com] [-originals-from /data=/immich] [-workers 4] [-verify=true] [-report DIR/report.json]
```

- `-target` is a new folder: `photos.db` (a fresh catalog with the install's people) and `library/`. It refuses the install's own `DATA_DIR`.
- The library is read with each person's own connection, as the running app reads it (a stored key, the bundled account, or the key Pocket Core hands out).
- `-originals-from` maps where Immich keeps originals inside its container to where this machine sees them (`/data` → the Immich `UPLOAD_LOCATION` mounted at `/immich`). Then originals are read from disk (hard-linked when on the same disk), else through Immich's API.
- Every original's SHA-1 is checked against Immich's while it is copied, and read back from the copy afterwards (`-verify`).
- A run can be repeated or resumed: what is there already is skipped.
- The install itself doesn't change; use it to see the report before a real move.

### What is carried

| Data | Into the Pocket library |
| --- | --- |
| Photos and videos, with their IDs | Copied (or hard-linked), SHA-1 checked; date as on the clock and the moment, size, GPS, place name, camera, description, rating |
| Favourites, archive, trash (with when) | Kept |
| Live Photos | The picture and its moving part, paired; the moving part hidden. A hidden video no picture points to shows in the timeline (listed) |
| Albums | With their IDs, names, descriptions, photos and the people they are shared with (roles kept; by email) |
| Stacks | With their IDs and top photo; a stack Immich left with one photo is left out (listed) |
| People | With their IDs, names, birth dates, hidden or not; their face boxes on each photo, read per photo from Immich's `/faces` (its search leaves the boxes out); people Immich's list hides (too few faces) come along when a face points to them; faces on nobody aren't carried (counted in one exception); the ML add-on rebuilds the faces' vectors |
| Viewer edits | Put back as edits (0.24.0; before, an edited copy was stacked on the photo) |
| Shared links | Listed as exceptions: make them again (the address changes) |
| Memories | Made again by the Pocket library |
| Locked folder | Not read (needs the person's PIN): listed |

### The report

One per person: the source and the target counted the same way (`assets, images, videos, live_parts, live_pairs, archived, trashed, favorites, located, albums, album_photos, album_members, stacks, stack_photos, people, named_people, faces`), `matches` and what differs, how many were copied, linked, skipped, verified, and every **exception** with its reason.

`TestLiveImmich` moves a library with a shared album, a stack, favourites, archive and trash from a live Immich and checks the report matches and a second run skips everything.

### The owner's library (2026-12-07)

A dry run on a copy of the owner's library (Immich 3.4.2, external; originals over NFS), `-workers 4`:
13 minutes to copy and SHA-1 check 18,799 originals (81 GB); a second run skipped all 18,799 and redid the rest in
1m20s. Source and target counted the same, and matched Immich's own database:

| | Count |
| --- | --- |
| Assets (images / videos) | 18,799 (14,078 / 4,721) |
| Live Photo pairs / hidden moving parts | 3,966 / 3,940 |
| In the trash | 220 |
| With a location (all got a place name) | 13,061 |
| Albums / photos in albums | 11 / 962 |
| Stacks / photos in them | 50 / 100 |
| People (named) | 400 (4) |
| Faces on people | 4,765 |

Exceptions (7): five stacks Immich had left with one photo (left out); 2,972 faces on nobody (not carried; the
ML add-on finds them again); one hidden Live Photo video no picture points to (shows in the timeline). No
duplicates, locked, offline or edited photos, no shared links.

Found by the first run and fixed: Immich 3.x's search leaves the face boxes out (now read per photo from
`/faces`), and Immich's people list leaves out people with few faces (they come along through their faces).
