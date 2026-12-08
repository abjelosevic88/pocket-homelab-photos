<p align="center"><img src="web/public/favicon.svg" width="72" alt=""></p>
<h1 align="center">Pocket Photos</h1>
<p align="center">The photos of a household in one private place: a library that feels like Apple Photos or Google Photos, albums, people, memories and places, on top of Immich — and the pictures sitting in Pocket Files and Pocket Documents, one tap away from the library.<br>Comes with its own Immich, set up for you — or works with yours.</p>
<p align="center">
  <a href="https://github.com/abjelosevic88/pocket-homelab-photos/actions"><img src="https://github.com/abjelosevic88/pocket-homelab-photos/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://github.com/abjelosevic88/pocket-homelab-photos/pkgs/container/pocket-homelab-photos"><img src="https://img.shields.io/badge/ghcr.io-amd64%20%7C%20arm64-blue" alt="image"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-green" alt="MIT"></a>
</p>

---

Pocket Photos is the everyday face of an [Immich](https://immich.app) server. Immich keeps doing what it is
good at — storing originals, phone backup, face recognition, smart search — and Pocket Photos gives everyone
on the box a calm, fast app in the same design as the other Pocket apps, signed in with Pocket Core. Each
person brings their own Immich library (an API key, a password, or the credentials Core already holds for
them); nobody — admins included — can browse somebody else's. Photos that ended up in a shared folder or
were scanned into the document archive can be picked and copied into the library without touching the
originals.

<p align="center"><img src="docs/screenshots/library.png" width="900" alt="All photos grouped by month: autumn in Sarajevo, a trip to Norway"></p>

<table>
  <tr>
    <td width="50%"><img src="docs/screenshots/viewer.png" alt="The viewer with the details panel: date, camera, place and rating"></td>
    <td width="50%"><img src="docs/screenshots/albums.png" alt="Albums: Autumn at home, Norway 2026, Iceland, Summer by the sea, Lisbon, New York at Christmas"></td>
  </tr>
  <tr>
    <td align="center"><sub>Swipe through, read the camera's details, add a description and stars.</sub></td>
    <td align="center"><sub>Albums for the trips and the seasons, shared with a link.</sub></td>
  </tr>
  <tr>
    <td width="50%"><img src="docs/screenshots/places.png" alt="Places: every photo with a location on a built-in world map"></td>
    <td width="50%"><img src="docs/screenshots/sources.png" alt="Picking photos in Pocket Files to import into the library"></td>
  </tr>
  <tr>
    <td align="center"><sub>Every place on a map that ships with the app — no tiles from anyone.</sub></td>
    <td align="center"><sub>Pick photos in Pocket Files or Pocket Documents; the originals stay put.</sub></td>
  </tr>
  <tr>
    <td width="50%"><img src="docs/screenshots/people.png" alt="People recognised by Immich"></td>
    <td width="50%"><img src="docs/screenshots/memories.png" alt="A memory from one year ago today"></td>
  </tr>
  <tr>
    <td align="center"><sub>People Immich recognised, named in place.</sub></td>
    <td align="center"><sub>On this day, a year ago.</sub></td>
  </tr>
  <tr>
    <td width="50%"><img src="docs/screenshots/clouds.png" alt="A connected Nextcloud: its photos by month, with what is already in the library and what has a place"></td>
    <td width="50%"><img src="docs/screenshots/clouds-map.png" alt="Places with the photos from connected clouds next to the library"></td>
  </tr>
  <tr>
    <td align="center"><sub>Your Nextcloud, Drive or Dropbox photos, reviewed in place.</sub></td>
    <td align="center"><sub>Cloud photos on the same map as your library.</sub></td>
  </tr>
</table>

<p align="center">
  <img src="docs/screenshots/phone-library.png" width="240" alt="The library on a phone">&nbsp;&nbsp;
  <img src="docs/screenshots/phone-viewer.png" width="240" alt="The viewer on a phone">&nbsp;&nbsp;
  <img src="docs/screenshots/library-dark.png" width="420" alt="Dark mode">
</p>

All screenshots use the fixture library — real photographs from Unsplash, made-up people and trips.
[How to refresh them](docs/screenshots/README.md).

## Immich included, or bring your own

**No Immich yet?** Pocket Photos can bring its own, and you never have to open it:

- It runs next to Pocket Photos with no port of its own. Only the app talks to it.
- On the first start Pocket Photos makes Immich's administrator for you.
- Everyone who signs in to Pocket Photos gets their own Immich account automatically, so their photos, albums and
  faces stay theirs. Each person also gets an Immich login for Immich's phone app, if you open its port.

**Already run Immich?** Point Pocket Photos at it instead. It never changes an Immich that already has an
administrator; everyone connects their own account there.

The same [docker-compose.yml](docker-compose.yml) does both: the bundled Immich is its `immich` profile.

### Which Immich versions

| | Immich |
| --- | --- |
| Bundled (pinned, by image digest) | **3.4.2** |
| Tested with an Immich you already run | **3.4.2** |

The bundled Immich never moves to a release nobody has tested: a newer Pocket Photos brings a newer pin, and the
pin is never lower than what your library already runs (Immich can't move its database back). An Immich you run
yourself may be any version; outside the tested range Pocket Photos shows a small banner and keeps working. How the
versions are tested, and how to roll an Immich update back: [docs/immich-versions.md](docs/immich-versions.md),
[docs/immich-rollback.md](docs/immich-rollback.md).

**Or no Immich at all (beta).** `LIBRARY_DRIVER=native` keeps the library in Pocket Photos itself: originals as files,
the catalog in SQLite, thumbnails and video made by libvips and ffmpeg, Live Photos and motion photos paired
([docs/native-library.md](docs/native-library.md)). Phones back up to either kind of library through a WebDAV inbox
that PhotoSync and similar apps understand ([docs/phone-backup.md](docs/phone-backup.md)), and backups are taken at one
point in time ([docs/backups.md](docs/backups.md)). Albums can be shared with other people on the same Photos or
with anyone through a link that always expires and can be revoked at once ([docs/sharing.md](docs/sharing.md));
the viewer's crop, rotate and mirror never touch the original. Place
names come from an offline GeoNames list, and search falls back to names, places, cameras, descriptions, albums and
people. Smart search (in English or 50+ other languages), faces, text in photos and duplicates come with a small ML
add-on of its own (`COMPOSE_PROFILES=ml`, about 1.5 GB of memory while it works, 100 MB idle, an Intel GPU if you
like), each part switched on and tuned by itself; people moved in from Immich are recognised again in new photos,
and any face can be put right by hand ([docs/ml.md](docs/ml.md)).

**Switch later, either way.** Settings → Your photo library moves an install from Immich to the Pocket library or
back: copy while everyone keeps working, read the report, accept what couldn't be carried, switch in a few
minutes, and move back within 30 days if you change your mind. Links keep working
([docs/moving.md](docs/moving.md)).

## What it does

**The library**
- Every photo and video grouped by day, month or year, newest or oldest first, a denser or roomier grid,
  endless scrolling; favorites, videos, recently added, archive and recently deleted with restore.
- Search the way Immich searches: in plain words ("dog on the beach"), by file name or by the text in the
  picture, filtered by type and dates.
- A full-screen viewer with swipe and keys, single-click/tap zoom, slideshow, videos and Live Photos, the camera's details and
  a map; descriptions and star ratings; crop, rotate and mirror without losing the original; download.

**Albums, people, memories, places**
- Create, rename and delete albums, add and remove a selection, share an album with other people here as
  editor or viewer; deleting an album keeps its photos. Stack photos and pull a stack apart again.
- People recognised by Immich, named in place; *On this day* memories; every photo with a location on a world
  map that ships with the app — no map tiles fetched from anyone.
- Sharing links with an expiry, a password, and download and metadata switches; revoke them any time.

**Getting photos in**
- Upload photos and videos by drag and drop with progress, cancel, retry and duplicate reporting; download a
  selection as a zip.
- Browse your home and shared folders in [Pocket Files](https://github.com/abjelosevic88/pocket-homelab-files)
  and the images in [Pocket Documents](https://github.com/abjelosevic88/pocket-homelab-documents), preview
  them and import the ones you pick. The source files stay where they are; Immich spots duplicates.
- Phone camera backup stays with the Immich mobile app, against the same server.

**Clouds — review in place, import what you pick** ([details](docs/clouds.md))
- Connect Nextcloud (through Pocket Core, or directly with an app password), any WebDAV server, an S3 bucket
  (Backblaze B2, Wasabi, MinIO…), Google Drive, OneDrive or Dropbox. Each person connects their own; nobody
  else sees them.
- Photos finds every photo and video there and reads its date, camera and GPS position — from the cloud's
  own metadata, or from the file with a few small range requests, never by copying the library — and keeps
  a thumbnail. Place names come from your Immich, nothing leaves the box.
- Jump through each cloud with the year/month timeline in the sidebar (the **Timeline** button on phones);
  counts follow your search and filters across the full index.
- Browse each cloud by month, filter to what is not in your library yet or has no location, open photos
  full size, see them on the Places map next to your Immich photos, and import the ones you want.
  The clouds are only ever read. New photos are picked up every few hours.

**With the other Pocket apps** (through [Pocket Core](https://github.com/abjelosevic88/pocket-homelab-core))
- Sign in with Pocket Core, and use the Immich credentials Core already keeps for you.
- Uses only `files:read` and `documents:read`; Core decides per person, and the source app checks folder,
  share and document access on every read.
- Pocket Search finds your photos and videos when you describe them (`!photos dog on the beach`), Pocket Day
  shows the photos and videos you took on a day, and Pocket Hub shows *On this day*: the earlier years with
  photos from today's date. Each one asks for the person in front of it only, through that person's own
  Immich, and can read nothing else here; someone without a library simply gets nothing.
- Attach a photo or video to a note, a task or anything else in another Pocket app with *Attach from Pocket*:
  it is kept there by its address (`pocket://photos/photo/<id>`), nothing is copied. Open the photo's details
  (or an album) and *Linked from* shows what points to it.

## Ask AI about a photo

Open a photo in the library or a cloud source and click **Ask AI** in the viewer
(the sparkle button on phones). Pocket Ask opens with a preview attached and an
editable question. Try “What does the error in this screenshot mean?”, “Read the
text in this photo”, or “Suggest a caption”. Press **Ask** to send it, then ask
follow-up questions in the same conversation.

Photos must be connected to Core, and Core must share Photos and Pocket AI with
your account. Sign in to Core and enable Pocket Ask when prompted. The model
selector uses the existing Pocket AI service; no separate API key is needed here.

Only after you press Ask does the preview go to Pocket AI and its model provider.
The preview is resized to at most 1,600 pixels on its longest side, so very small
text may not be readable. The original is unchanged, cloud photos do not need
importing, and your cloud credentials are not shared. This action supports photos,
not video analysis. Your questions are saved as private Pocket AI conversations.

## Run it

Pick one of three ways. Whichever you choose, open Pocket Photos afterwards and create the first account (or set
`ADMIN_EMAIL` / `ADMIN_PASSWORD`). See [docker-compose.yml](docker-compose.yml), [configuration](docs/configuration.md)
and the [API](docs/api.md). Put it behind HTTPS and set `SECURE_COOKIES=true`.

### With Pocket Core: one click

In [Pocket Core](https://github.com/abjelosevic88/pocket-homelab-core), go to **Apps → Install app → Pocket Photos**.
It installs Pocket Photos with its own Immich, keeps photos in a `photos` folder in the app's folder, and signs
everyone in with Pocket Core.

### With its own Immich (Docker Compose)

Download [docker-compose.yml](docker-compose.yml) and [.env.example](.env.example) (save it as `.env`, set
`BASE_URL` and `DB_PASSWORD`), then:

```sh
mkdir -p photos                      # or set PHOTOS_FOLDER in .env
docker compose up -d                 # .env has COMPOSE_PROFILES=immich: the app and Immich start together
```

- Immich takes a minute or two on its first start; then Pocket Photos makes its administrator, and everyone who
  signs in gets their own Immich account.
- Immich runs four containers (server, machine learning for faces and search, Postgres, Redis); plan for about
  2–3 GB of memory.
- Immich has no port of its own. For Immich's phone app (backing up the camera roll) and web page, uncomment `2283`
  under `ports`; each person finds their Immich login under Settings → Your photo library. Uncomment `/dev/dri`
  under `devices` for hardware video transcoding.

### With the Immich you already run

Use the same compose file without the profile: drop `COMPOSE_PROFILES` from `.env` and point Pocket Photos at your
server.

```sh
IMMICH_URL=http://your-immich:2283 IMMICH_PUBLIC_URL=https://immich.example.com docker compose up -d
```

Or as a single container:

```sh
docker run -d --name pocket-photos -p 8080:8080 -v ./data:/data \
  -e BASE_URL=https://photos.example.com -e TZ=Europe/Berlin \
  -e IMMICH_URL=http://immich-server:2283 -e IMMICH_PUBLIC_URL=https://immich.example.com \
  ghcr.io/abjelosevic88/pocket-homelab-photos:latest
```

Everyone connects their Immich account under **Settings → Your photo library** (an API key or email and password,
or the login Pocket Core keeps for them). `IMMICH_PUBLIC_URL` is where sharing links open, so recipients need to reach
it. Pocket Photos never changes an Immich that already has an administrator.

Switching an install later between the Pocket library and Immich: Settings → Your photo library
([docs/moving.md](docs/moving.md)). To point an install from the included Immich at another Immich that holds the
same library, remove `COMPOSE_PROFILES` from `.env`, set `IMMICH_URL`, then stop the four `immich-*` services and
run `docker compose up -d`.

On a Pocket Box, set `CORE_URL` and `CORE_REGISTRATION_KEY`: the app registers itself, people sign in with
Pocket Core, and Pocket Files and Pocket Documents appear under *Sources* with nothing to configure — and so
does each person's Nextcloud. Google Drive, OneDrive and Dropbox need your own OAuth client registration
(`GOOGLE_*`, `MICROSOFT_*`, `DROPBOX_*`; the steps are in [Clouds](docs/clouds.md) and in the app).

Immich 3.3 is the tested API target (structured search filters and the non-destructive edits API). Immich
remains the system of record for originals, albums, faces, sharing and trash — back it up on its own (with the
included Immich: the `photos` folder and Immich's database, using Immich's own database backups under its
Administration → Job settings, which land in `photos/backups`). Pocket Photos' `./data` holds accounts, each person's
sealed Immich connection and, with the included Immich, the sealed Immich logins — keep it with `secret.key`;
`pocket-photos backup` writes a consistent copy of the database.

## Build

```sh
make web build      # React UI into web/dist, then the Go binary that embeds it
make run            # no login, on :8080, against IMMICH_URL (default http://localhost:2283)
make test           # Go tests + type-check the UI
make e2e            # browser suite + screenshots against the fixture library (no Immich needed)
```

Go 1.26, Node 22. Stack: Go (chi, modernc SQLite), React 19 + Vite. Install FFmpeg on PATH for cloud video thumbnails when the provider has no preview; the Docker image includes it.
The fixture library is real photography from Unsplash — [credits](scripts/fixtures/README.md) and
[attribution](docs/attribution.md).

## License

MIT
