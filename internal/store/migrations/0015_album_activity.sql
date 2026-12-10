CREATE TABLE IF NOT EXISTS native_album_activity (
  id         TEXT PRIMARY KEY,
  album_id   TEXT NOT NULL REFERENCES native_albums(id) ON DELETE CASCADE,
  asset_id   TEXT NOT NULL DEFAULT '',
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind       TEXT NOT NULL,
  body       TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS native_album_activity_album ON native_album_activity(album_id, created_at DESC);
