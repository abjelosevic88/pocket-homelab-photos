-- Sidecars (docs/phone-backup.md): the .aae (an iPhone's edits) and .xmp files
-- phones send along with a photo. They were listed in the inbox and thrown
-- away; now they are kept.

-- In the Pocket library, next to their original (originals/<user>/YYYY/MM/,
-- the original's name with the sidecar's extension). Like originals they are
-- never changed once written: a new version is a new file, the old one is
-- removed (after the open backup holds). They are in the backup manifest, so
-- backups carry them and restore-verify checks them.
CREATE TABLE native_sidecars (
  asset_id TEXT NOT NULL REFERENCES native_assets(id) ON DELETE CASCADE,
  name     TEXT NOT NULL COLLATE NOCASE,  -- the name it came with (IMG_0001.AAE)
  owner_id INTEGER NOT NULL,
  path     TEXT NOT NULL UNIQUE,          -- relative to LIBRARY_DIR
  size     INTEGER NOT NULL,
  checksum TEXT NOT NULL,                 -- SHA-1, hex
  added_at TEXT NOT NULL,
  PRIMARY KEY (asset_id, name)
);

-- In the phone inbox: a sidecar is attached to its photo (sidecar_of, the
-- photo's ID) or waits for it in DATA_DIR/inbox-sidecars (spool): its photo
-- hasn't arrived yet, or the library (Immich) has no place for it.
ALTER TABLE inbox_entries ADD COLUMN sidecar_of TEXT NOT NULL DEFAULT '';
ALTER TABLE inbox_entries ADD COLUMN spool TEXT NOT NULL DEFAULT '';
CREATE INDEX inbox_entries_spool ON inbox_entries(user_id) WHERE spool <> '';
