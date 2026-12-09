-- Speed at 100,000 photos (docs/benchmark.md, S100).
--
-- native_rev counts the changes that can change what a person sees in the
-- timeline or may rank in a smart search: the driver keeps the month list and
-- the visible photos of a query in memory and asks again only when n moved.
-- Triggers keep it, so no write path can forget to.
CREATE TABLE native_rev (
  id INTEGER PRIMARY KEY CHECK (id IN (1, 2)),
  n  INTEGER NOT NULL
);
INSERT INTO native_rev(id, n) VALUES (1, 0);
-- row 2 counts face changes alone: only a person's photos depend on them, and
-- the ML add-on adds faces all through an import
INSERT INTO native_rev(id, n) VALUES (2, 0);

-- Which months each change of row 1 touched ('' = can't tell: count all
-- again; a photo leaving an album as it is deleted logs its month itself), so a month list is brought up to date by counting those months
-- alone. Only the last 20,000 changes are kept; older lists are counted whole.
CREATE TABLE native_rev_log (
  rev   INTEGER NOT NULL,
  month TEXT NOT NULL
);
CREATE INDEX native_rev_log_rev ON native_rev_log(rev);
CREATE TRIGGER native_rev_log_trim AFTER INSERT ON native_rev_log BEGIN
  DELETE FROM native_rev_log WHERE rev < NEW.rev - 20000;
END;

-- (a new upload is 'new' until its metadata is read, and not shown till then)
CREATE TRIGGER native_rev_asset_add AFTER INSERT ON native_assets WHEN NEW.status <> 'new' BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), substr(NEW.sort_at,1,7));
END;
CREATE TRIGGER native_rev_asset_change AFTER UPDATE OF owner_id, sort_at, added_at, kind, status, live_of, stack_id, trashed_at, archived, favorite, city
  ON native_assets BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), substr(OLD.sort_at,1,7));
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), substr(NEW.sort_at,1,7));
END;
CREATE TRIGGER native_rev_asset_gone AFTER DELETE ON native_assets BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), substr(OLD.sort_at,1,7));
END;
CREATE TRIGGER native_rev_stack_add AFTER INSERT ON native_stacks BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), '');
END;
CREATE TRIGGER native_rev_stack_change AFTER UPDATE ON native_stacks BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), '');
END;
CREATE TRIGGER native_rev_stack_gone AFTER DELETE ON native_stacks BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), '');
END;
CREATE TRIGGER native_rev_album_asset_add AFTER INSERT ON native_album_assets BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) SELECT (SELECT n FROM native_rev WHERE id = 1), substr(sort_at,1,7) FROM native_assets WHERE id = NEW.asset_id;
END;
CREATE TRIGGER native_rev_album_asset_gone AFTER DELETE ON native_album_assets BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) SELECT (SELECT n FROM native_rev WHERE id = 1), substr(sort_at,1,7) FROM native_assets WHERE id = OLD.asset_id;
END;
CREATE TRIGGER native_rev_member_add AFTER INSERT ON native_album_members BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), '');
END;
CREATE TRIGGER native_rev_member_change AFTER UPDATE ON native_album_members BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), '');
END;
CREATE TRIGGER native_rev_member_gone AFTER DELETE ON native_album_members BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), '');
END;
CREATE TRIGGER native_rev_album_change AFTER UPDATE OF owner_id ON native_albums BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), '');
END;
CREATE TRIGGER native_rev_album_gone AFTER DELETE ON native_albums BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), '');
END;
CREATE TRIGGER native_rev_face_add AFTER INSERT ON native_faces BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 2;
END;
CREATE TRIGGER native_rev_face_change AFTER UPDATE OF asset_id, person_id ON native_faces BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 2;
END;
CREATE TRIGGER native_rev_face_gone AFTER DELETE ON native_faces BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 2;
END;

-- A place filter (city) walked the whole timeline to find a city's photos.
CREATE INDEX native_assets_city ON native_assets(owner_id, city, sort_at DESC, id DESC);
-- The month list and the visible photos read only this index, not the rows.
-- (by month first, so the month list counts in the index's order)
CREATE INDEX native_assets_visible ON native_assets(owner_id, substr(sort_at,1,7), live_of, status, stack_id, trashed_at, archived, kind, favorite, sort_at, id);

-- A worker took its next job by reading every queued job of its kind and
-- sorting them (6 ms at 33,000 thumbnails queued, on the writer: uploads
-- waited behind it and an import slowed as its queue grew). In id order the
-- first queued one is it.
DROP INDEX native_jobs_next;
CREATE INDEX native_jobs_queue ON native_jobs(kind, state, id);

-- Reading a photo's metadata looked for its Live Photo half by file name with
-- a LIKE that read every photo of the person (34 ms at 100,000, on the
-- writer, for every photo), and for a motion photo's video by derived_from
-- with no index (18 ms): an import slowed as the library grew.
CREATE INDEX native_assets_stem ON native_assets(owner_id, lower(name));
CREATE INDEX native_assets_derived ON native_assets(derived_from) WHERE derived_from IS NOT NULL;
