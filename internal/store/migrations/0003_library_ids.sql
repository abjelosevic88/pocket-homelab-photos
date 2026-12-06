-- Pocket's public IDs and the IDs one library store gives the same thing
-- (internal/library IDMap). No row: the ID is the same on both sides (a
-- library that was always in Immich keeps Immich's IDs). Rows come with a
-- move between drivers, and are never deleted while an ID they hold may still
-- be published somewhere.
CREATE TABLE IF NOT EXISTS library_ids (
  kind TEXT NOT NULL,        -- asset | album | person | stack | link
  instance TEXT NOT NULL,    -- the store: "immich:<address>" or "native"
  source_id TEXT NOT NULL,   -- that store's own ID
  pocket_id TEXT NOT NULL,   -- the ID everything outside the driver sees
  created_at TEXT NOT NULL,
  PRIMARY KEY (kind, instance, source_id),
  UNIQUE (kind, instance, pocket_id)
);
