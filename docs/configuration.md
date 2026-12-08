# Configuration

All configuration comes from environment variables. Credentials never belong in Git.

| Variable | Default | Purpose |
| --- | --- | --- |
| `HOST`, `PORT` | `0.0.0.0`, `8080` | HTTP listener |
| `DATA_DIR` | `./data` | Persistent account database, encryption key and Core registration |
| `DB_PATH` | `DATA_DIR/pocket-photos.db` | SQLite database |
| `BASE_URL` | empty | Browser URL; required for OIDC callback registration, and the address of shared links of the Pocket library |
| `SHARE_URL` | `BASE_URL` | Where shared links of the Pocket library are opened, when that is another address (e.g. a proxy on the internet that lets only `/s/` through: see [sharing.md](sharing.md)) |
| `IMMICH_URL` | empty | Trusted server address for direct account connections; optional `/api` suffix |
| `IMMICH_PUBLIC_URL` | empty | Immich browser URL used to open sharing links |
| `IMMICH_BUNDLED` | off (`auto` with the sample compose file's `immich` profile) | `auto`: a fresh Immich at `IMMICH_URL` (the sample's `immich` profile) gets its administrator from the app (`pocket-photos@pocket.invalid`, password sealed in `data/`), and everyone gets their own Immich account plus an API key on first use. An Immich that already has an administrator is left alone and people connect their own accounts. `true`: always the bundled one. |
| `LIBRARY_DRIVER` | a fresh install with no Immich: `native`; with `IMMICH_BUNDLED` or `COMPOSE_PROFILES=immich`: `immich-bundled`; with `IMMICH_URL`: `immich-external` | Where a **new** install's library lives: `native` (the Pocket library, [native-library.md](native-library.md)), `immich-bundled` or `immich-external`. An install in use keeps the library it has; after a move in Settings that choice wins ([moving.md](moving.md)). |
| `COMPOSE_PROFILES` | empty | Passed into the app by the sample compose file: `immich` means its own Immich is the library (as `IMMICH_BUNDLED=auto`). |
| `MOVE_KEEP_DAYS` | `30` | After a move, how long the old library is kept read-only and a move back is offered. |
| `IMMICH_ORIGINALS` | empty | `CONTAINER_PATH=LOCAL_PATH`: where Immich keeps originals and where this container sees them (e.g. `/data=/immich-photos`). A move from Immich reads them from disk; hard links when inside one mount with `LIBRARY_DIR`. |
| `LIBRARY_DIR` | `DATA_DIR/library` | Native only: where originals (`originals/<user>/YYYY/MM/`), thumbnails and encoded videos (`derived/`) are kept |
| `ML_URL`, `ML_TOKEN` | with `COMPOSE_PROFILES=ml`: `http://pocket-photos-ml:3003`; else empty | Native only: the ML add-on for smart search, faces and text in photos, and its token ([ml.md](ml.md)). Its parts are switched on in Settings → Your photo library |
| `NATIVE_METADATA_WORKERS`, `NATIVE_THUMBNAIL_WORKERS`, `NATIVE_VIDEO_WORKERS` | from the memory limit | Native only: how many of each job run at once. Unset = sized from the container's memory limit (below 1 GB: one each) |
| `NATIVE_VIDEO_ACCEL` | empty | Native only: `qsv` or `vaapi` for hardware video encoding (needs `/dev/dri`); empty = software (libx264) |
| `NATIVE_VIDEO_HEIGHT` | `720` | Native only: the height videos that browsers can't play are encoded to |
| `TRASH_DAYS` | `30` | Native only: how long the trash keeps photos |
| `INBOX_ENABLED` | `true` | The phone backup inbox (WebDAV at `/dav`, [phone-backup.md](phone-backup.md)); works on every driver |
| `WATCH_DIR` | empty | A watched folder: files dropped in `WATCH_DIR/<email or username>/` are added to that person's library |
| `WATCH_AFTER` | `move` | What happens to a watched file once it is in the library: `move` (to `.imported/`), `keep` or `delete` |
| `WATCH_INTERVAL` | `1m` | How often the watched folder is looked at; a file is taken once it has stopped changing |
| `COMPOSE_PROFILES` | – | Compose, not the app: `immich` starts the bundled Immich (the sample `.env` and Pocket Core's installer set it) |
| `DB_PASSWORD`, `PHOTOS_FOLDER`, `IMMICH_DB_DIR`, `IMMICH_MODEL_DIR`, `IMMICH_VERSION` | –, `./photos`, `./immich/postgres`, `./immich/model-cache`, `release` | Compose file only: the bundled Immich's database password, where photos are kept, its database and machine-learning model cache, and its version |
| `CORE_URL` | empty | Pocket Core internal URL |
| `CORE_REGISTRATION_KEY` | empty | Key authorizing initial app registration |
| `CORE_APP_URL` | `BASE_URL` | URL Core uses to reach Photos |
| `ADMIN_EMAIL`, `ADMIN_PASSWORD`, `ADMIN_NAME` | empty, empty, `Admin` | Create the first account on an empty database; password at least 8 characters |
| `AUTH_MODE` | `local` | `local`, `proxy`, or explicitly trusted-network-only `none` |
| `AUTH_PROXY_HEADER` | `Remote-User` | Identity from a trusted authentication proxy |
| `AUTH_PROXY_EMAIL_HEADER` | `Remote-Email` | Email from that proxy |
| `SESSION_TTL` | `720h` | Browser session lifetime |
| `SECURE_COOKIES` | `false` | Set `true` behind HTTPS |
| `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` | empty | Optional explicit OIDC provider; takes precedence over Core |
| `OIDC_NAME` | `single sign-on` | Sign-in button label |
| `OIDC_AUTO_CREATE` | `true` | Provision accounts from a verified OIDC identity |
| `METRICS_ENABLED` | `true` | Expose numeric request/uptime metrics at `/metrics` |
| `TRUST_PROXY` | `true` | Use forwarded client IP headers from a trusted proxy |
| `TZ` | `UTC` | Server timezone |
| `LOG_LEVEL`, `LOG_FORMAT` | `info`, `text` | Logging (`debug`/`info`/`warn`/`error`; `text`/`json`) |
| `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` | empty | Google Drive in [Clouds](clouds.md): your own OAuth client, redirect `BASE_URL/api/v1/clouds/oauth/gdrive/callback` |
| `MICROSOFT_CLIENT_ID`, `MICROSOFT_CLIENT_SECRET`, `MICROSOFT_TENANT` | empty, empty, `common` | OneDrive: an Entra app registration, redirect `…/oauth/onedrive/callback` |
| `DROPBOX_APP_KEY`, `DROPBOX_APP_SECRET` | empty | Dropbox: a scoped app, redirect `…/oauth/dropbox/callback` |
| `CLOUD_SCAN_INTERVAL` | `6h` | How often connected clouds are scanned for new photos |

Direct Immich API keys or session tokens are sealed with AES-256-GCM under `DATA_DIR/secret.key`; only ciphertext is kept in SQLite. Password sign-in sends the password once to Immich and saves its session token, not the password. A user without a direct connection asks Core for that user's Immich service credential. Box-wide credentials are not automatically shared between local users.

Cloud passwords, keys and OAuth tokens are sealed the same way. `DATA_DIR/cloud-thumbs` holds the cached thumbnails of indexed clouds; it can be left out of backups (they are made again on demand). Place names come from Immich's reverse geocoder, so the Immich API key needs the `map.search` permission for them.

Back up the complete `DATA_DIR` privately. `pocket-photos backup -o /data/backups/photos.db` creates a consistent SQLite snapshot. Keep `secret.key` alongside the backup and protect `core.token` and `core.token.oidc` if present. Restore while the app is stopped. These files do not include Immich's originals or database.

`pocket-photos reset-password -email person@example.com` resets a local password and prints a newly generated one. Handle that output as a secret.

Only set proxy authentication behind a trusted proxy that replaces incoming identity headers. Do not expose `AUTH_MODE=none` outside an isolated development instance. Requests that mutate data reject cross-origin browser requests. Images and videos are authenticated and returned with `private, no-cache` and an ETag: the browser keeps a copy but asks before each use, and gets a body-less 304 only after the library has checked the person may still see the photo (so a picture taken away, such as an album left, is not shown from the cache). Upstream authentication headers, cookies and redirect destinations are never exposed as browser credentials.
