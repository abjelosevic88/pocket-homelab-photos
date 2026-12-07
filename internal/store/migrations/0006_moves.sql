-- Moving the library between drivers (internal/mover, server/libmove.go).

-- One move: from the active driver to another, copied (and copied again)
-- while the library stays in use, then switched over. state: copying | copied
-- | failed | cancelled | switching | switched | rolled_back.
CREATE TABLE library_moves (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  from_driver TEXT NOT NULL,
  to_driver   TEXT NOT NULL,
  state       TEXT NOT NULL,
  step        TEXT NOT NULL DEFAULT '',  -- what it is doing now, in words
  options     TEXT NOT NULL DEFAULT '{}', -- the target's address and the like (JSON)
  error       TEXT NOT NULL DEFAULT '',
  runs        INTEGER NOT NULL DEFAULT 0,
  accepted_at TEXT,
  accepted_by TEXT,
  accepted    TEXT NOT NULL DEFAULT '[]', -- the exceptions the admin accepted (their keys, JSON)
  switched_at TEXT,
  keep_until  TEXT,                       -- the old library stays, read-only, until then
  created_by  TEXT NOT NULL DEFAULT '',
  created_at  TEXT NOT NULL,
  updated_at  TEXT NOT NULL
);

-- Each person's part of a move: the checkpoint a run continues from and the last report.
CREATE TABLE library_move_people (
  move_id    INTEGER NOT NULL REFERENCES library_moves(id) ON DELETE CASCADE,
  user_id    INTEGER NOT NULL,
  email      TEXT NOT NULL,
  state      TEXT NOT NULL,              -- waiting | copying | copied | failed
  done       INTEGER NOT NULL DEFAULT 0,
  total      INTEGER NOT NULL DEFAULT 0,
  report     TEXT NOT NULL DEFAULT '',   -- mover.Report (JSON)
  error      TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (move_id, user_id)
);

-- What belongs to the library in each store (internal/mover Ledger): the Pocket
-- IDs a move carried into a store or read from it. A move removes from a target
-- only what is here, never what was in it on its own.
CREATE TABLE library_ledger (
  instance   TEXT NOT NULL,
  kind       TEXT NOT NULL,
  pocket_id  TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (instance, kind, pocket_id)
) WITHOUT ROWID;
