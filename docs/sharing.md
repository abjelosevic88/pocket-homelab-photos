# Shared links (the Pocket library)

A shared link opens an album, or photos you chose, for anyone who has the link. They don't need an account.
On Immich, links are Immich's own, opened at `IMMICH_PUBLIC_URL`. This page is about the Pocket library's links
(`LIBRARY_DRIVER=native`).

## Using them

- **Share** on an album (album owners only) or on a selection of your photos (at most 10,000).
- Every link **expires**: in 24 hours, 7 days, 30 days, 3 months or a year. It can't last longer than a year.
- **Password** (optional, 8–72 characters). After 5 wrong tries from one address, or 30 in all, the link refuses
  new passwords for 15 minutes. Browsers that already opened it keep working. A right password is remembered by that
  browser for 24 hours (never past the expiry).
- **Allow downloads**: each original, and *Download all* as one ZIP (two ZIPs at a time across all links). Originals
  are the files as the camera made them, location included, and without your edits. Without details, their names
  are `photo-0001.jpg`, … instead of the files' own.
- **Allow guests to add photos** (album links only, opt-in): renders a zero-JS upload form on `/s/<key>` (`POST /s/<key>/upload`)
  that ingests photos and videos into the album owner's library and adds them to the album. Bounded to 2 concurrent
  uploads globally, 25 files / 256 MB per submit, and 200 files per hour per link.
- **Include photo details and locations**: the date, place, camera and description under each photo. Without it the
  page shows none of these. Thumbnails and previews never carry metadata, and videos are played from a copy with
  every tag taken out (place, camera, dates).
- **Sharing** lists your links. **Revoke** ends a link at once: the next request, even for one picture, gets
  *This link doesn't work*.
- An album link shows the album as it is when it is opened: photos you add show up and photos you take out
  disappear. Photos in the trash are never shown. Deleting the album ends the link. **Only your own photos** in the
  album are shown: photos other people added to it, or photos of theirs you may only look at, never are.
- Edited photos are shown edited.

## The address

`BASE_URL/s/<key>`. Set `SHARE_URL` when links should open somewhere else.

Everything a link opens is under `/s/`. To let people outside your network open links without exposing the app,
publish only that path. For example, in Caddy on a public host:

```caddy
share.example.com {
	@share path /s/*
	handle @share {
		reverse_proxy pocket-photos:8080
	}
	respond 404
}
```

Then set `SHARE_URL=https://share.example.com`. Sign-in, the API and the WebDAV inbox are not reachable there.

## How it is built

- **The key** is 43 characters: the link's ID (16 bytes) and an HMAC-SHA256 of the ID and a random nonce, cut to
  16 bytes. The HMAC uses a key derived from `DATA_DIR/secret.key`. The key itself is never stored, so a copy of
  the database alone opens no link. A new `secret.key` ends every link.
- **Every request checks the link again**: that the key's HMAC matches (compared in constant time), that the link
  hasn't expired or been revoked, and that the photo is in the album or the link right now and isn't in the trash.
  A malformed, forged, expired or revoked key gets the same 404 page, so a 404 tells nothing about which.
- **The pages** are made on the server with no JavaScript at all. The Content-Security-Policy is
  `default-src 'none'`, plus pictures and video from the same site, styles with a nonce, and forms to the same
  site only. Pages also send `Referrer-Policy: no-referrer` (the key is in the address), `X-Robots-Tag: noindex`,
  `X-Frame-Options: DENY` and `Cache-Control: private, no-store`. Pictures are `private, no-cache` with an ETag,
  so the browser asks again each time and the link is checked again.
- **The password** is stored with bcrypt. The browser keeps an HttpOnly, SameSite=Lax cookie that holds
  only the link's path and an HMAC over the link's ID, nonce, password hash and the cookie's own expiry. It is
  Secure whenever the address is https. A password try is counted before bcrypt runs, so guesses sent in parallel
  can't get past the limit.
- **Work started by visitors** is bounded. A video's copy without metadata is made once (one at a time per video,
  in a render slot of its own that the app never waits for), and a failure isn't retried for 10 minutes. The same
  holds for edited pictures made again after a restore.
- **A move away** from the Pocket library deletes its links, so moving back doesn't bring old links to life.
- **Tables**: `native_links` and `native_link_assets` (migration 0011), which cascade when the person, album or
  photo is deleted.

Tests: `TestSharedLinksOpenOnlyWhatTheyShare`, `TestAlbumLinkFollowsTheAlbum`, `TestNoLinksWithoutKeyOrAddress`,
`TestSharedVideoLeavesItsPlaceOut` , `TestAlbumLinkShowsOnlyTheOwnersPhotos` (internal/library/native) and `TestSharedLinkPages`, `TestSharedLinkDownloads`
(internal/server).

## Security review

Done on 2026-12-08 by a separate reviewer that read the code cold (not the design notes), with tests written to
confirm each finding. Then fixed, with a regression test for each one that could be tested:

| # | Finding | Severity | Fix |
| --- | --- | --- | --- |
| 1 | An album link served every photo in the album. A viewer of someone else's album could add that person's photo to their own album and publish it; editors' photos went public too | **High** | A link shows only its owner's own photos (`shareFrom`). `TestAlbumLinkShowsOnlyTheOwnersPhotos` fails without the fix |
| 2 | The password limit was checked before bcrypt and counted after it, so parallel guesses got through (59 checks instead of 5). The per-address count trusts `X-Forwarded-For` when `TRUST_PROXY` is on | Medium | A try is counted before the check (`shareTry`), and the per-link cap (30 per 15 min) holds whatever the address. Minimum password raised from 4 to 8 characters. The parallel case is in `TestSharedLinkPages` |
| 3 | 30 wrong passwords lock a link for everyone for 15 minutes | Medium/low | Accepted: only someone who already has the link can do it, browsers already unlocked keep working, and a right password gives its try back. Revoke and re-share if it is abused |
| 4 | Visitors can start unbounded work: ZIPs of 10,000 originals, a stripped copy of every video | Medium/low | Two ZIPs at a time; stripped copies one per video, in a slot of their own, failures not retried for 10 minutes. A ZIP already streaming finishes after a revoke |
| 5 | Two plays of one new video wrote the same temporary file | Low | One copy per video at a time, a unique temporary name |
| 6 | A crop near the largest integer overflowed the bounds check (owner only) | Low | A check that can't overflow, with a test |
| 7 | One global lock for every edit; anonymous requests waited on it and retried failed renders on every request | Low | A lock per photo; failures remembered for 10 minutes |
| 8 | Without details, file names still showed (`Content-Disposition`, ZIP) | Low | Neutral names. Originals keep their metadata, which the share dialog says |
| 9 | The unlock cookie wasn't Secure unless `SECURE_COOKIES` was set | Low | Secure whenever the address is https |
| 10 | The password form was refused behind a proxy that rewrites Host to a `SHARE_URL` host | Low | `SHARE_URL`'s host is accepted as an origin |
| 11 | Links came back after moving to Immich and back | Info | A move away from the Pocket library deletes them |
| 12 | Fixed temporary names in `still()` could clash between an edit and a job | Info | Unique names |

Checked and found fine: the token design (HMAC-SHA256 with domain separation, strict base64 so one key has one
spelling, constant-time comparison, the same 404 for every bad key), the unlock cookie, the per-request access
checks, html/template escaping of labels and album names, the CSP and headers, no Referer and no logging of keys,
caching, parameterised SQL, and no path or argument injection into vips or ffmpeg.
