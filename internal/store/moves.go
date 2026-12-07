package store

import (
	"context"
	"database/sql"
	"errors"
	"sync"
)

// Keys of the install's library settings that a switch writes (Settings → Library).
const (
	// KVLibraryDriver is the driver the install switched to; it wins over
	// LIBRARY_DRIVER (a switch moved the photos there). Unset: LIBRARY_DRIVER.
	KVLibraryDriver = "library:driver"
	// KVLibraryImmichURL is the Immich address a move to "Immich I already run" set.
	KVLibraryImmichURL = "library:immich_url"
	KVLibraryDir       = "library:dir" // where the Pocket library was put (Settings → a move to it)
	// KVLibraryFirstDriver is the driver a fresh install started with (kept so
	// a later start with no LIBRARY_DRIVER keeps it).
	KVLibraryFirstDriver = "library:first_driver"
)

// LibraryDriver is the driver the install uses now: the one a switch chose, else
// the one it started with, else what the configuration says.
func (s *Store) LibraryDriver(ctx context.Context, configured string, explicit bool) string {
	if d := s.KV(ctx, KVLibraryDriver); d != "" {
		return d
	}
	if !explicit {
		if d := s.KV(ctx, KVLibraryFirstDriver); d != "" {
			return d
		}
	}
	return configured
}

// Move is one move between drivers (library_moves).
type Move struct {
	ID         int64   `json:"id"`
	From       string  `json:"from"`
	To         string  `json:"to"`
	State      string  `json:"state"`
	Step       string  `json:"step"`
	Options    string  `json:"-"`
	Error      string  `json:"error,omitempty"`
	Runs       int     `json:"runs"`
	AcceptedAt *string `json:"accepted_at,omitempty"`
	AcceptedBy *string `json:"accepted_by,omitempty"`
	Accepted   string  `json:"-"`
	SwitchedAt *string `json:"switched_at,omitempty"`
	KeepUntil  *string `json:"keep_until,omitempty"`
	CreatedBy  string  `json:"created_by"`
	CreatedAt  string  `json:"created_at"`
	UpdatedAt  string  `json:"updated_at"`
}

const moveCols = `id, from_driver, to_driver, state, step, options, error, runs, accepted_at, accepted_by, accepted, switched_at, keep_until, created_by, created_at, updated_at`

func scanMove(row interface{ Scan(...any) error }) (*Move, error) {
	var m Move
	err := row.Scan(&m.ID, &m.From, &m.To, &m.State, &m.Step, &m.Options, &m.Error, &m.Runs, &m.AcceptedAt, &m.AcceptedBy, &m.Accepted,
		&m.SwitchedAt, &m.KeepUntil, &m.CreatedBy, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// CreateMove starts a move record.
func (s *Store) CreateMove(ctx context.Context, from, to, options, by string) (*Move, error) {
	now := Now()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO library_moves(from_driver, to_driver, state, options, created_by, created_at, updated_at) VALUES(?,?,?,?,?,?,?)`,
		from, to, "copying", options, by, now, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetMove(ctx, id)
}

// GetMove reads one move.
func (s *Store) GetMove(ctx context.Context, id int64) (*Move, error) {
	return scanMove(s.DB.QueryRowContext(ctx, `SELECT `+moveCols+` FROM library_moves WHERE id=?`, id))
}

// LastMove is the newest move (nil when there was none).
func (s *Store) LastMove(ctx context.Context) (*Move, error) {
	m, err := scanMove(s.DB.QueryRowContext(ctx, `SELECT `+moveCols+` FROM library_moves ORDER BY id DESC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

// LastSwitch is the newest move that switched the install (nil when none).
func (s *Store) LastSwitch(ctx context.Context) (*Move, error) {
	m, err := scanMove(s.DB.QueryRowContext(ctx, `SELECT `+moveCols+` FROM library_moves WHERE state='switched' ORDER BY id DESC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

// UpdateMove writes a move's changing fields.
func (s *Store) UpdateMove(ctx context.Context, m *Move) error {
	m.UpdatedAt = Now()
	_, err := s.DB.ExecContext(ctx, `UPDATE library_moves SET state=?, step=?, options=?, error=?, runs=?, accepted_at=?, accepted_by=?, accepted=?,
		switched_at=?, keep_until=?, updated_at=? WHERE id=?`, m.State, m.Step, m.Options, m.Error, m.Runs, m.AcceptedAt, m.AcceptedBy, m.Accepted,
		m.SwitchedAt, m.KeepUntil, m.UpdatedAt, m.ID)
	return err
}

// SetMoveStep writes only what the move is doing now.
func (s *Store) SetMoveStep(ctx context.Context, id int64, step string) {
	_, _ = s.DB.ExecContext(ctx, `UPDATE library_moves SET step=?, updated_at=? WHERE id=?`, step, Now(), id)
}

// MovePerson is a person's part of a move.
type MovePerson struct {
	UserID    int64  `json:"user_id"`
	Email     string `json:"email"`
	State     string `json:"state"`
	Done      int    `json:"done"`
	Total     int    `json:"total"`
	Report    string `json:"-"`
	Error     string `json:"error,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// SaveMovePerson writes a person's checkpoint.
func (s *Store) SaveMovePerson(ctx context.Context, moveID int64, p *MovePerson) error {
	p.UpdatedAt = Now()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO library_move_people(move_id, user_id, email, state, done, total, report, error, updated_at) VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(move_id, user_id) DO UPDATE SET email=excluded.email, state=excluded.state, done=excluded.done, total=excluded.total,
		report=CASE WHEN excluded.report='' THEN library_move_people.report ELSE excluded.report END, error=excluded.error, updated_at=excluded.updated_at`,
		moveID, p.UserID, p.Email, p.State, p.Done, p.Total, p.Report, p.Error, p.UpdatedAt)
	return err
}

// MovePeople are the people of a move, with their last reports.
func (s *Store) MovePeople(ctx context.Context, moveID int64) ([]MovePerson, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT user_id, email, state, done, total, report, error, updated_at FROM library_move_people WHERE move_id=? ORDER BY email`, moveID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MovePerson
	for rows.Next() {
		var p MovePerson
		if err := rows.Scan(&p.UserID, &p.Email, &p.State, &p.Done, &p.Total, &p.Report, &p.Error, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Ledger is library_ledger (mover.Ledger), kept in memory per store once read.
type Ledger struct {
	s  *Store
	mu sync.Mutex
	m  map[string]map[string]bool // instance+kind → IDs
}

// Ledger opens the ledger.
func (s *Store) Ledger() *Ledger { return &Ledger{s: s, m: map[string]map[string]bool{}} }

func (l *Ledger) load(instance, kind string) map[string]bool {
	k := instance + "\x00" + kind
	if ids, ok := l.m[k]; ok {
		return ids
	}
	ids := map[string]bool{}
	rows, err := l.s.DB.Query(`SELECT pocket_id FROM library_ledger WHERE instance=? AND kind=?`, instance, kind)
	if err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				ids[id] = true
			}
		}
		rows.Close()
	}
	l.m[k] = ids
	return ids
}

// Has says whether a move carried id into instance or read it from there.
func (l *Ledger) Has(instance, kind, id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.load(instance, kind)[id]
}

// Add writes IDs down for a store.
func (l *Ledger) Add(ctx context.Context, instance, kind string, ids []string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	have := l.load(instance, kind)
	var todo []string
	for _, id := range ids {
		if id != "" && !have[id] {
			todo = append(todo, id)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	tx, err := l.s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO library_ledger(instance, kind, pocket_id, created_at) VALUES(?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	now := Now()
	for _, id := range todo {
		if _, err := stmt.ExecContext(ctx, instance, kind, id, now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, id := range todo {
		have[id] = true
	}
	return nil
}

// Forget drops a store from the ledger (its copy was freed).
func (l *Ledger) Forget(ctx context.Context, instance string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k := range l.m {
		delete(l.m, k)
	}
	_, err := l.s.DB.ExecContext(ctx, `DELETE FROM library_ledger WHERE instance=?`, instance)
	return err
}
