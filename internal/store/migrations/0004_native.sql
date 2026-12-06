-- The Pocket library (LIBRARY_DRIVER=native, internal/library/native): the
-- catalog of originals kept on disk under LIBRARY_DIR. Every ID is a Pocket
-- UUID (what everything outside the driver sees). Originals are never changed
-- after they are written; everything else (pictures, playable videos) is made
-- from them by the jobs below and can be made again.

CREATE TABLE native_assets (
  id            TEXT PRIMARY KEY,
  owner_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  checksum      TEXT NOT NULL,              -- SHA-1 of the original, hex (as Immich keeps it, so moves can match)
  path          TEXT NOT NULL UNIQUE,       -- the original, relative to LIBRARY_DIR
  name          TEXT NOT NULL,              -- the file name it came with
  mime          TEXT NOT NULL DEFAULT '',
  kind          TEXT NOT NULL,              -- image | video
  size          INTEGER NOT NULL,
  taken_local   TEXT NOT NULL DEFAULT '',   -- the clock where it was taken, no zone: 2024-06-14T18:20:00
  taken         TEXT NOT NULL DEFAULT '',   -- the moment, RFC 3339, when the zone is known
  sort_at       TEXT NOT NULL,              -- what the timeline sorts by (taken_local, else the file's date)
  added_at      TEXT NOT NULL,
  file_modified TEXT NOT NULL DEFAULT '',
  width         INTEGER NOT NULL DEFAULT 0,
  height        INTEGER NOT NULL DEFAULT 0,
  orientation   INTEGER NOT NULL DEFAULT 0,
  duration_ms   INTEGER NOT NULL DEFAULT 0,
  lat           REAL,
  lon           REAL,
  city          TEXT NOT NULL DEFAULT '',
  state         TEXT NOT NULL DEFAULT '',
  country       TEXT NOT NULL DEFAULT '',
  make          TEXT NOT NULL DEFAULT '',
  model         TEXT NOT NULL DEFAULT '',
  lens          TEXT NOT NULL DEFAULT '',
  f_number      REAL,
  exposure      TEXT NOT NULL DEFAULT '',
  iso           INTEGER,
  focal_length  REAL,
  description   TEXT NOT NULL DEFAULT '',
  rating        INTEGER NOT NULL DEFAULT 0,
  favorite      INTEGER NOT NULL DEFAULT 0,
  archived      INTEGER NOT NULL DEFAULT 0,
  trashed_at    TEXT,                       -- in Recently deleted since
  content_id    TEXT NOT NULL DEFAULT '',   -- Apple's ContentIdentifier: pairs a Live Photo's picture and video
  live_video_id TEXT,                       -- a picture: the moving part of its Live Photo / motion photo
  live_of       TEXT,                       -- a video: the picture it belongs to (then it isn't in the timeline)
  derived_from  TEXT,                       -- a motion photo's video, cut out of this picture's original
  stack_id      TEXT,
  thumbhash     TEXT NOT NULL DEFAULT '',
  video_codec   TEXT NOT NULL DEFAULT '',
  encoded       TEXT NOT NULL DEFAULT '',   -- a playable copy (relative to LIBRARY_DIR); '' = the original plays
  status        TEXT NOT NULL DEFAULT 'new',-- new (metadata not read yet) | ready | failed
  error         TEXT NOT NULL DEFAULT '',
  meta_at       TEXT NOT NULL DEFAULT '',
  thumb_at      TEXT NOT NULL DEFAULT '',
  video_at      TEXT NOT NULL DEFAULT ''
);
-- One original per person: an upload with the same bytes is the photo already there.
CREATE UNIQUE INDEX native_assets_checksum ON native_assets(owner_id, checksum);
CREATE INDEX native_assets_timeline ON native_assets(owner_id, sort_at DESC, id DESC);
CREATE INDEX native_assets_content ON native_assets(owner_id, content_id) WHERE content_id <> '';
CREATE INDEX native_assets_stack ON native_assets(stack_id) WHERE stack_id IS NOT NULL;
CREATE INDEX native_assets_trash ON native_assets(trashed_at) WHERE trashed_at IS NOT NULL;

-- Every ID a photo was ever published under (a de-duplicated upload that came
-- with its own Pocket ID, a library moved in twice): they all open the same photo.
CREATE TABLE native_asset_aliases (
  alias    TEXT PRIMARY KEY,
  asset_id TEXT NOT NULL REFERENCES native_assets(id) ON DELETE CASCADE
);

CREATE TABLE native_albums (
  id          TEXT PRIMARY KEY,
  owner_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name        TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  cover_id    TEXT,
  created_at  TEXT NOT NULL,
  updated_at  TEXT NOT NULL
);
CREATE INDEX native_albums_owner ON native_albums(owner_id);

-- The people an album is shared with (the owner is native_albums.owner_id).
CREATE TABLE native_album_members (
  album_id TEXT NOT NULL REFERENCES native_albums(id) ON DELETE CASCADE,
  user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  role     TEXT NOT NULL DEFAULT 'viewer', -- editor | viewer
  added_at TEXT NOT NULL,
  PRIMARY KEY (album_id, user_id)
);
CREATE INDEX native_album_members_user ON native_album_members(user_id);

CREATE TABLE native_album_assets (
  album_id TEXT NOT NULL REFERENCES native_albums(id) ON DELETE CASCADE,
  asset_id TEXT NOT NULL REFERENCES native_assets(id) ON DELETE CASCADE,
  added_by INTEGER,
  added_at TEXT NOT NULL,
  PRIMARY KEY (album_id, asset_id)
);
CREATE INDEX native_album_assets_asset ON native_album_assets(asset_id);

CREATE TABLE native_stacks (
  id         TEXT PRIMARY KEY,
  owner_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  primary_id TEXT NOT NULL,
  created_at TEXT NOT NULL
);

CREATE TABLE native_people (
  id         TEXT PRIMARY KEY,
  owner_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name       TEXT NOT NULL DEFAULT '',
  birth_date TEXT NOT NULL DEFAULT '',
  hidden     INTEGER NOT NULL DEFAULT 0,
  face_id    TEXT,                          -- the face shown for them
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX native_people_owner ON native_people(owner_id);

-- A face on a photo: a box in fractions of the upright picture (0–1).
CREATE TABLE native_faces (
  id        TEXT PRIMARY KEY,
  asset_id  TEXT NOT NULL REFERENCES native_assets(id) ON DELETE CASCADE,
  person_id TEXT REFERENCES native_people(id) ON DELETE SET NULL,
  x1 REAL NOT NULL, y1 REAL NOT NULL, x2 REAL NOT NULL, y2 REAL NOT NULL,
  source    TEXT NOT NULL DEFAULT 'native', -- native | immich (came with a move)
  embedding BLOB,
  created_at TEXT NOT NULL
);
CREATE INDEX native_faces_asset ON native_faces(asset_id);
CREATE INDEX native_faces_person ON native_faces(person_id);

-- The viewer's reversible edits, in Pocket's own format (sdk PhotoEdit, JSON).
CREATE TABLE native_edits (
  asset_id   TEXT PRIMARY KEY REFERENCES native_assets(id) ON DELETE CASCADE,
  edits      TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

-- Work on an asset that is done in the background: read its metadata, make
-- its pictures, make a playable video. A job can run again any number of
-- times (it writes beside and renames), so one that was cut off is retried.
CREATE TABLE native_jobs (
  id         INTEGER PRIMARY KEY,
  kind       TEXT NOT NULL,                -- metadata | thumbnail | video
  asset_id   TEXT NOT NULL REFERENCES native_assets(id) ON DELETE CASCADE,
  state      TEXT NOT NULL DEFAULT 'queued', -- queued | running | failed
  attempts   INTEGER NOT NULL DEFAULT 0,
  run_after  TEXT NOT NULL,
  error      TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE (kind, asset_id)
);
CREATE INDEX native_jobs_next ON native_jobs(kind, state, run_after);

-- A backup is a single point in time: while a hold is open nothing the
-- catalog snapshot refers to is removed from disk. Deletions wait here.
CREATE TABLE native_holds (
  id         TEXT PRIMARY KEY,
  reason     TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
CREATE TABLE native_deferred_deletes (
  path      TEXT PRIMARY KEY,               -- relative to LIBRARY_DIR
  queued_at TEXT NOT NULL
);

-- The phone inbox (WebDAV): what each person's phone has sent, so a phone
-- that lists the folder sees its files there and doesn't send them again.
CREATE TABLE inbox_entries (
  user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  path        TEXT NOT NULL,                -- "/2024/IMG_0001.HEIC", "/Camera/" for a folder
  dir         INTEGER NOT NULL DEFAULT 0,
  size        INTEGER NOT NULL DEFAULT 0,
  modified    TEXT NOT NULL DEFAULT '',
  asset_id    TEXT NOT NULL DEFAULT '',
  driver      TEXT NOT NULL DEFAULT '',     -- the library that took it
  duplicate   INTEGER NOT NULL DEFAULT 0,
  received_at TEXT NOT NULL,
  PRIMARY KEY (user_id, path)
);

-- The watched folder: files taken in (or that failed), by their place and size.
CREATE TABLE watch_files (
  path        TEXT PRIMARY KEY,             -- relative to WATCH_DIR
  user_id     INTEGER NOT NULL,
  size        INTEGER NOT NULL,
  mtime       TEXT NOT NULL,
  asset_id    TEXT NOT NULL DEFAULT '',
  error       TEXT NOT NULL DEFAULT '',
  imported_at TEXT NOT NULL
);
