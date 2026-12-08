-- Reversible edits and shared links in the Pocket library (0.24.0).

-- native_edits held only edits kept for a move back (an edited copy was
-- stacked on the photo). live=1 rows are the viewer's edits, shown: the
-- photo's size after them and the ThumbHash of its edited thumbnail.
ALTER TABLE native_edits ADD COLUMN live INTEGER NOT NULL DEFAULT 0;
ALTER TABLE native_edits ADD COLUMN width INTEGER NOT NULL DEFAULT 0;
ALTER TABLE native_edits ADD COLUMN height INTEGER NOT NULL DEFAULT 0;
ALTER TABLE native_edits ADD COLUMN thumbhash TEXT NOT NULL DEFAULT '';

-- A link anyone can open, to an album (as it is when opened) or to chosen
-- photos. The link's key is never stored: it is an HMAC of the ID and nonce
-- under DATA_DIR/secret.key, so the database alone can't open a link.
-- Deleting the row revokes it at once.
CREATE TABLE native_links (
  id             TEXT PRIMARY KEY,
  owner_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  nonce          TEXT NOT NULL,
  kind           TEXT NOT NULL,                  -- album | photos
  album_id       TEXT REFERENCES native_albums(id) ON DELETE CASCADE,
  label          TEXT NOT NULL DEFAULT '',
  password_hash  TEXT NOT NULL DEFAULT '',       -- bcrypt, '' when none
  expires_at     TEXT NOT NULL,                  -- RFC 3339 UTC; always set
  allow_download INTEGER NOT NULL DEFAULT 0,
  show_metadata  INTEGER NOT NULL DEFAULT 0,
  created_at     TEXT NOT NULL,
  opened_at      TEXT NOT NULL DEFAULT '',
  opens          INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX native_links_owner ON native_links(owner_id);

CREATE TABLE native_link_assets (
  link_id  TEXT NOT NULL REFERENCES native_links(id) ON DELETE CASCADE,
  asset_id TEXT NOT NULL REFERENCES native_assets(id) ON DELETE CASCADE,
  position INTEGER NOT NULL,
  PRIMARY KEY (link_id, asset_id)
);
CREATE INDEX native_link_assets_asset ON native_link_assets(asset_id);
