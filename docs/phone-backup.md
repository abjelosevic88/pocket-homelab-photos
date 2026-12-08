# Phone backup: the inbox

Pocket Photos takes photos from phones through a **WebDAV inbox** at `BASE_URL/dav/`. Any backup app that can upload to WebDAV works; PhotoSync (iOS and Android) is the one tested against. It works on every driver: with Immich behind it, the photos go into the person's Immich library; with the Pocket library, into that.

## Setting up a phone

1. Settings → Phone backup in Pocket Photos shows the address and your username, and makes an **app password** (an API token, `pphotos_…`). Your normal password and single sign-on are not accepted here.
2. In PhotoSync: Settings → Configure → WebDAV → add a server. Server = the address (HTTPS, port 443), path `/dav/`, login = your email (or username) and the app password. Choose it as the target of auto-transfer, "Originals" and, for Live Photos, "Photo + video".
3. FolderSync, Nextcloud-style uploaders or `curl -T file https://…/dav/` work the same way.

## The Pocket Photos iPhone app

The app (Forgejo `Homelab/homelab-photos-app`) signs in through `/app-signin` in the system sign-in sheet (Pocket Core single sign-on or a password), with PKCE: the page's Allow button sends a one-time code to `pocketphotos://signed-in`, which the app trades at `POST /api/v1/auth/app/exchange {code, verifier}` for its own API token ("Pocket Photos app · <device>", under Account → API tokens). It asks `POST /api/v1/photos/assets/check` which photos are there already, then sends the rest to the inbox with a background upload (`PUT /dav/…`, `Authorization: Bearer`, `X-OC-Mtime`). Files over 64 MB go as a resumable upload (`/api/v1/photos/uploads`, 32 MB pieces): after a lost connection or a pause only the missing pieces are sent again, and the file reaches the library once, when its checksum matches.

## What the inbox does

- `PUT` adds the file through the driver's upload. The same file again (per person) is answered with success and not added twice; an upload cut off half-way adds nothing.
- `PROPFIND` lists what the inbox has received (so apps that check before sending see their files), `MKCOL` makes folders (only remembered, the library has no folders).
- `DELETE` and `MOVE` never remove a photo from the library: they only forget the inbox entry.
- **Sidecars `.aae` and `.xmp` are kept** (an iPhone's edits, metadata from a desktop app). One whose photo is in the same inbox folder (matched by name: `IMG_0001.AAE`, `IMG_O0001.AAE` or `IMG_0001.HEIC.xmp` with `IMG_0001.HEIC`) goes next to the photo's original in the Pocket library (`IMG_0001.AAE` beside `IMG_0001.HEIC`), and into backups with it. One that arrives before its photo waits in `DATA_DIR/inbox-sidecars` and moves next to the photo when it arrives; on Immich, which has no place for a sidecar after the upload, they stay there (back up `DATA_DIR`). Settings → Phone backup counts them. Larger than 16 MB is refused (413), not cut short. `GET` gives a sidecar back; `DELETE` of one still waiting removes it, one kept with its photo stays like the photo.
- Other files phones send along (`.thm`, `.json`, `Thumbs.db`, `.nomedia`, …) are accepted and listed but not kept.
- On Immich drivers the upload is spooled to `DATA_DIR/inbox-spool` first (Immich needs the length up front), so leave room there for the largest video.

`INBOX_ENABLED=false` switches it off.

## What an acknowledgement means

A `201`/`204` from the inbox, and the `201` with `X-Photo-ID` that ends a resumable upload, are sent only once the photo (or sidecar) is on disk: the file and its folder are synced, and the catalog's commit is made with `synchronous=FULL` (the rest of the app runs with `NORMAL`). So a phone that was told "uploaded" never has to send it again after a crash or a power cut; a phone that wasn't told sends it again and gets the photo already there.

Resumable uploads: each piece is acknowledged once it is on disk too. When every piece is there but the file never reached the library (the server stopped right after the last piece, or the library didn't answer), asking for the upload again (`POST /api/v1/photos/uploads` with the same file, or `GET …/uploads/{id}`), sending any piece again, or the server starting finishes it.

Tested by killing the server process (SIGKILL) at the points that matter: after a photo's file is placed but before its commit, after the commit, after the acknowledgement, and right after the last piece of a resumable upload (`TestUploadSurvivesAbruptShutdown`, `TestBackupSurvivesAbruptShutdown`): after the restart everything acknowledged, sidecars included, is in a backup and passes restore-verify. A real power cut (lost page cache) can't be simulated in a test; that is what the syncs above are for.

### The iPhone app and edits

The app backs up the **originals** of each photo (the picture, a RAW beside it, a Live Photo's video). It does not send the edits made in Photos (the `.adjustmentData` resource, an `.AAE` when exported) or the edited render: a photo edited on the iPhone is backed up as it was taken. The server keeps `.aae` files now, so the app could send them along (as `<name>.AAE` in the photo's folder) in a later version; until then, apps like PhotoSync that send `.AAE` files keep the edits.

## Android

**Decision (2026-12-08, proposed in the plan's phase 5):** Android phones back up through the WebDAV inbox with a
backup app. There is no Pocket Photos app for Android for now. Build one only if the pilot (phase 6) shows that
the inbox apps aren't good enough.

Why the inbox is enough for now:

- **The server already does the Android-specific work.** Motion photos (`MVIMG_…`, `PXL_….MP`, Samsung) are found
  by their XMP and split into a picture and a clip. The same file sent twice is one photo. A cut-off upload adds
  nothing. Every acknowledgement is durable (see above).
- **Android lets backup apps run in the background** (WorkManager, content observers), which iOS does not. That
  background limit was the main reason for the iPhone app.
- Apps to use (not yet tried against the inbox on a real Android phone; that is the pilot's check 2):
  1. **PhotoSync**: the same setup as on iOS, and the app the inbox was built against.
  2. **FolderSync** (free with ads, or Pro): a "To remote" sync of `DCIM/Camera` to the WebDAV account, set to
     *instant sync*, with deletion off.
  3. Nextcloud-style uploaders also work: they send to `/dav/` like any WebDAV client.

What the inbox lacks compared with the iPhone app (the reasons there might be an Android app later):

| | iPhone app | Android + WebDAV app |
| --- | --- | --- |
| Skips photos the library already has (a checksum check before sending) | yes (`POST /assets/check`) | no: the file is sent, and the server answers "already there" |
| Resumes a large video after a lost connection | yes (32 MB pieces) | no: it starts again from the beginning |
| Sign-in | the server's own page (single sign-on) | an app password typed into the app |

**Build an Android app if** the pilot's checks 2 and 3 below fail on Android, or if resending large videos costs
too much on mobile data. It would be a small app built like the iPhone app: sign-in through `/app-signin` with
PKCE, `POST /api/v1/photos/assets/check`, then resumable uploads (`/api/v1/photos/uploads`), run by WorkManager
when MediaStore changes. The server side for it already exists.

## The watched folder

`WATCH_DIR=/watch` (mount a host folder there): files in `/watch/<email or username>/…` go into that person's library once they have stopped changing for 20 seconds. `WATCH_AFTER` = `move` (to `.imported/` beside them), `keep` or `delete`.

## Tests still to record

These need the real phones, so they are a checklist for the owner:

1. **PhotoSync on iOS**: auto-transfer of 20 photos including a Live Photo, a HEIC and a 4K video; each appears once, the Live Photo paired.
2. **PhotoSync on Android**: the same, with a motion photo (`MVIMG_`/`PXL_….MP`).
3. **Interrupted upload**: start a large video, switch to airplane mode half-way, switch back; PhotoSync resends, and the library shows it once.
4. **Locked phone**: start a background transfer of ~100 photos, lock the phone, wait 15 minutes, unlock. Write down how many arrived while locked, and check that the rest arrive afterwards without duplicates (PhotoSync's background transfer on iOS needs "Background Refresh" and location triggers or the Shortcuts automation).
