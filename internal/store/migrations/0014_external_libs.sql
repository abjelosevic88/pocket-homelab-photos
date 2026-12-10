-- External read-in-place libraries: index existing folders on disk without copying originals.
CREATE TABLE native_external_libs (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  owner_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name         TEXT    NOT NULL,
  path         TEXT    NOT NULL,
  last_scan_at TEXT    NOT NULL DEFAULT '',
  last_error   TEXT    NOT NULL DEFAULT '',
  asset_count  INTEGER NOT NULL DEFAULT 0,
  created_at   TEXT    NOT NULL,
  UNIQUE(owner_id, path)
);

ALTER TABLE native_assets ADD COLUMN external_id INTEGER REFERENCES native_external_libs(id) ON DELETE CASCADE;
CREATE INDEX native_assets_external ON native_assets(external_id, path) WHERE external_id IS NOT NULL;
