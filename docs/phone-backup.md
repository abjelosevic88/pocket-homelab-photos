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
- Sidecars (`.aae`, `.xmp`, `.thm`, …) are accepted and listed but not kept.
- On Immich drivers the upload is spooled to `DATA_DIR/inbox-spool` first (Immich needs the length up front), so leave room there for the largest video.

`INBOX_ENABLED=false` switches it off.

## The watched folder

`WATCH_DIR=/watch` (mount a host folder there): files in `/watch/<email or username>/…` go into that person's library once they have stopped changing for 20 seconds. `WATCH_AFTER` = `move` (to `.imported/` beside them), `keep` or `delete`.

## Tests still to record

These need the real phones, so they are a checklist for the owner:

1. **PhotoSync on iOS**: auto-transfer of 20 photos including a Live Photo, a HEIC and a 4K video; each appears once, the Live Photo paired.
2. **PhotoSync on Android**: the same, with a motion photo (`MVIMG_`/`PXL_….MP`).
3. **Interrupted upload**: start a large video, switch to airplane mode half-way, switch back; PhotoSync resends, and the library shows it once.
4. **Locked phone**: start a background transfer of ~100 photos, lock the phone, wait 15 minutes, unlock. Write down how many arrived while locked, and check that the rest arrive afterwards without duplicates (PhotoSync's background transfer on iOS needs "Background Refresh" and location triggers or the Shortcuts automation).
