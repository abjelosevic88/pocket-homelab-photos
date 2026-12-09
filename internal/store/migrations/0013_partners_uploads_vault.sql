-- Partner sharing (household library sharing), guest upload links, and PIN-locked folder.

-- Whole-library sharing between people on this install.
CREATE TABLE native_partners (
  owner_id         INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  partner_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  show_in_timeline INTEGER NOT NULL DEFAULT 0,
  created_at       TEXT    NOT NULL,
  PRIMARY KEY (owner_id, partner_id),
  CHECK (owner_id <> partner_id)
);
CREATE INDEX native_partners_partner ON native_partners(partner_id);

CREATE TRIGGER native_rev_partner_add AFTER INSERT ON native_partners BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), '');
END;
CREATE TRIGGER native_rev_partner_change AFTER UPDATE ON native_partners BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), '');
END;
CREATE TRIGGER native_rev_partner_gone AFTER DELETE ON native_partners BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), '');
END;

-- Guest upload links (album links only, opt-in).
ALTER TABLE native_links ADD COLUMN allow_upload INTEGER NOT NULL DEFAULT 0;

-- Locked folder: PIN-protected photos hidden from timeline, search, albums, memories, map and shares.
ALTER TABLE native_assets ADD COLUMN locked INTEGER NOT NULL DEFAULT 0;
CREATE INDEX native_assets_locked ON native_assets(owner_id, locked, sort_at DESC, id DESC) WHERE locked = 1;

CREATE TRIGGER native_rev_asset_locked AFTER UPDATE OF locked ON native_assets BEGIN
  UPDATE native_rev SET n = n + 1 WHERE id = 1;
  INSERT INTO native_rev_log(rev, month) VALUES ((SELECT n FROM native_rev WHERE id = 1), substr(OLD.sort_at,1,7));
END;

CREATE TABLE native_vault_pins (
  user_id    INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  pin_hash   TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
