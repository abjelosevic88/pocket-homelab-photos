-- The ML add-on for the Pocket library (docs/ml.md): smart search, faces and
-- text in photos. Everything here is made again by the add-on ("scan missing"):
-- a backup that leaves it out loses only time.

-- What the add-on has done for a photo, per kind (embed | faces | ocr) and the
-- model that did it: a photo without a row (or with an older model) is worked
-- through again by the catch-up.
CREATE TABLE native_ml (
  asset_id TEXT NOT NULL REFERENCES native_assets(id) ON DELETE CASCADE,
  kind     TEXT NOT NULL,
  model    TEXT NOT NULL,
  done_at  TEXT NOT NULL,
  PRIMARY KEY (asset_id, kind)
);

-- Smart search: one picture vector per photo (float32, little-endian, unit length).
CREATE TABLE native_embeddings (
  asset_id TEXT PRIMARY KEY REFERENCES native_assets(id) ON DELETE CASCADE,
  model    TEXT NOT NULL,
  vec      BLOB NOT NULL
);

-- Faces: the add-on's model beside every face vector (a moved-in face gets
-- one when the add-on reads its box), and how sure the finder was.
ALTER TABLE native_faces ADD COLUMN model TEXT NOT NULL DEFAULT '';
ALTER TABLE native_faces ADD COLUMN score REAL NOT NULL DEFAULT 0;
-- 1: a new face waiting for the people moved in to have their vectors before
-- it is matched (so it lands on them, not on a new person of its own).
ALTER TABLE native_faces ADD COLUMN pending INTEGER NOT NULL DEFAULT 0;
CREATE INDEX native_faces_pending ON native_faces(pending) WHERE pending = 1;

-- Text in photos, searchable (Match "ocr").
CREATE VIRTUAL TABLE native_ocr USING fts5(asset_id UNINDEXED, text, tokenize = 'unicode61 remove_diacritics 2');
CREATE TRIGGER native_ocr_gone AFTER DELETE ON native_assets BEGIN
  DELETE FROM native_ocr WHERE asset_id = old.id;
END;
