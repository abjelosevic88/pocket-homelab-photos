-- Metadata search in the Pocket library (SQLite FTS5): the words a photo can
-- be found by without the ML add-on (file name, place, camera, description,
-- the albums it is in, the people on it). Kept current by the triggers below,
-- so every way a photo, an album or a person changes reaches the index.
--
-- native_assets has no INTEGER PRIMARY KEY, so its rowids may change on a
-- VACUUM: the index uses its own stable numbers (native_search_ids).

CREATE TABLE native_search_ids (
  n        INTEGER PRIMARY KEY,
  asset_id TEXT NOT NULL UNIQUE
);

CREATE VIRTUAL TABLE native_search USING fts5(
  name, place, camera, description, albums, people,
  tokenize = 'unicode61 remove_diacritics 2'
);

-- What a photo is found by.
CREATE VIEW native_search_doc AS
SELECT a.id AS asset_id,
       a.name AS name,
       trim(a.city || ' ' || a.state || ' ' || a.country) AS place,
       trim(a.make || ' ' || a.model || ' ' || a.lens) AS camera,
       a.description AS description,
       COALESCE((SELECT group_concat(al.name, ' ') FROM native_album_assets aa JOIN native_albums al ON al.id = aa.album_id
                 WHERE aa.asset_id = a.id), '') AS albums,
       COALESCE((SELECT group_concat(DISTINCT p.name) FROM native_faces f JOIN native_people p ON p.id = f.person_id
                 WHERE f.asset_id = a.id AND p.name <> ''), '') AS people
FROM native_assets a;

-- ---- photos ----
CREATE TRIGGER native_search_asset_add AFTER INSERT ON native_assets BEGIN
  INSERT OR IGNORE INTO native_search_ids(asset_id) VALUES (new.id);
  INSERT INTO native_search(rowid, name, place, camera, description, albums, people)
    SELECT i.n, d.name, d.place, d.camera, d.description, d.albums, d.people
    FROM native_search_doc d JOIN native_search_ids i ON i.asset_id = d.asset_id WHERE d.asset_id = new.id;
END;

CREATE TRIGGER native_search_asset_change AFTER UPDATE OF name, city, state, country, make, model, lens, description ON native_assets BEGIN
  DELETE FROM native_search WHERE rowid = (SELECT n FROM native_search_ids WHERE asset_id = new.id);
  INSERT INTO native_search(rowid, name, place, camera, description, albums, people)
    SELECT i.n, d.name, d.place, d.camera, d.description, d.albums, d.people
    FROM native_search_doc d JOIN native_search_ids i ON i.asset_id = d.asset_id WHERE d.asset_id = new.id;
END;

CREATE TRIGGER native_search_asset_gone AFTER DELETE ON native_assets BEGIN
  DELETE FROM native_search WHERE rowid = (SELECT n FROM native_search_ids WHERE asset_id = old.id);
  DELETE FROM native_search_ids WHERE asset_id = old.id;
END;

-- ---- albums: a photo added or taken out, an album renamed ----
CREATE TRIGGER native_search_album_add AFTER INSERT ON native_album_assets BEGIN
  DELETE FROM native_search WHERE rowid = (SELECT n FROM native_search_ids WHERE asset_id = new.asset_id);
  INSERT INTO native_search(rowid, name, place, camera, description, albums, people)
    SELECT i.n, d.name, d.place, d.camera, d.description, d.albums, d.people
    FROM native_search_doc d JOIN native_search_ids i ON i.asset_id = d.asset_id WHERE d.asset_id = new.asset_id;
END;

CREATE TRIGGER native_search_album_remove AFTER DELETE ON native_album_assets BEGIN
  DELETE FROM native_search WHERE rowid = (SELECT n FROM native_search_ids WHERE asset_id = old.asset_id);
  INSERT INTO native_search(rowid, name, place, camera, description, albums, people)
    SELECT i.n, d.name, d.place, d.camera, d.description, d.albums, d.people
    FROM native_search_doc d JOIN native_search_ids i ON i.asset_id = d.asset_id WHERE d.asset_id = old.asset_id;
END;

CREATE TRIGGER native_search_album_rename AFTER UPDATE OF name ON native_albums BEGIN
  DELETE FROM native_search WHERE rowid IN (SELECT i.n FROM native_search_ids i JOIN native_album_assets aa ON aa.asset_id = i.asset_id
                                            WHERE aa.album_id = new.id);
  INSERT INTO native_search(rowid, name, place, camera, description, albums, people)
    SELECT i.n, d.name, d.place, d.camera, d.description, d.albums, d.people
    FROM native_search_doc d JOIN native_search_ids i ON i.asset_id = d.asset_id
    WHERE d.asset_id IN (SELECT asset_id FROM native_album_assets WHERE album_id = new.id);
END;

-- ---- people: a face named, moved or gone, a person renamed ----
CREATE TRIGGER native_search_face_add AFTER INSERT ON native_faces BEGIN
  DELETE FROM native_search WHERE rowid = (SELECT n FROM native_search_ids WHERE asset_id = new.asset_id);
  INSERT INTO native_search(rowid, name, place, camera, description, albums, people)
    SELECT i.n, d.name, d.place, d.camera, d.description, d.albums, d.people
    FROM native_search_doc d JOIN native_search_ids i ON i.asset_id = d.asset_id WHERE d.asset_id = new.asset_id;
END;

CREATE TRIGGER native_search_face_change AFTER UPDATE OF person_id ON native_faces BEGIN
  DELETE FROM native_search WHERE rowid = (SELECT n FROM native_search_ids WHERE asset_id = new.asset_id);
  INSERT INTO native_search(rowid, name, place, camera, description, albums, people)
    SELECT i.n, d.name, d.place, d.camera, d.description, d.albums, d.people
    FROM native_search_doc d JOIN native_search_ids i ON i.asset_id = d.asset_id WHERE d.asset_id = new.asset_id;
END;

CREATE TRIGGER native_search_face_gone AFTER DELETE ON native_faces BEGIN
  DELETE FROM native_search WHERE rowid = (SELECT n FROM native_search_ids WHERE asset_id = old.asset_id);
  INSERT INTO native_search(rowid, name, place, camera, description, albums, people)
    SELECT i.n, d.name, d.place, d.camera, d.description, d.albums, d.people
    FROM native_search_doc d JOIN native_search_ids i ON i.asset_id = d.asset_id WHERE d.asset_id = old.asset_id;
END;

CREATE TRIGGER native_search_person_rename AFTER UPDATE OF name ON native_people BEGIN
  DELETE FROM native_search WHERE rowid IN (SELECT i.n FROM native_search_ids i JOIN native_faces f ON f.asset_id = i.asset_id
                                            WHERE f.person_id = new.id);
  INSERT INTO native_search(rowid, name, place, camera, description, albums, people)
    SELECT i.n, d.name, d.place, d.camera, d.description, d.albums, d.people
    FROM native_search_doc d JOIN native_search_ids i ON i.asset_id = d.asset_id
    WHERE d.asset_id IN (SELECT asset_id FROM native_faces WHERE person_id = new.id);
END;

-- the photos already in the library
INSERT INTO native_search_ids(asset_id) SELECT id FROM native_assets;
INSERT INTO native_search(rowid, name, place, camera, description, albums, people)
  SELECT i.n, d.name, d.place, d.camera, d.description, d.albums, d.people
  FROM native_search_doc d JOIN native_search_ids i ON i.asset_id = d.asset_id;
