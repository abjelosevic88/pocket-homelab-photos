-- Putting the ML add-on's work right by hand, and photos that look the same
-- (docs/ml.md).

-- 1: a face placed, or put on its person, by hand: the faces job never moves it
-- and doesn't make new people out of it.
ALTER TABLE native_faces ADD COLUMN manual INTEGER NOT NULL DEFAULT 0;

-- "Not a face": the box is kept so the faces job doesn't find it there again.
CREATE TABLE native_face_rejects (
  asset_id TEXT NOT NULL REFERENCES native_assets(id) ON DELETE CASCADE,
  x1 REAL NOT NULL, y1 REAL NOT NULL, x2 REAL NOT NULL, y2 REAL NOT NULL
);
CREATE INDEX native_face_rejects_asset ON native_face_rejects(asset_id);

-- Photos that look the same (their smart-search vectors nearly equal), in
-- groups: a photo is in one group at most. Keeping a group's photos ends it;
-- the photos checked are in native_ml (kind 'duplicates') and aren't checked
-- again unless the setting changes.
CREATE TABLE native_duplicates (
  asset_id TEXT PRIMARY KEY REFERENCES native_assets(id) ON DELETE CASCADE,
  group_id TEXT NOT NULL
);
CREATE INDEX native_duplicates_group ON native_duplicates(group_id);
