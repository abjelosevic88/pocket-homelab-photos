package native

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// Partner is one household library share: either someone you share your
// library with, or someone who shares theirs with you.
type Partner struct {
	Email          string `json:"email"`
	Name           string `json:"name,omitempty"`
	ShowInTimeline bool   `json:"show_in_timeline"`
	CreatedAt      string `json:"created_at,omitempty"`
}

// Partners lists both directions of whole-library sharing for a person.
type Partners struct {
	SharingWith []Partner `json:"sharing_with"`
	SharedBy    []Partner `json:"shared_by"`
}

// partnerCache caches partner_id → owner_ids with show_in_timeline=1, keyed by native_rev id=1.
type partnerCache struct {
	mu       sync.Mutex
	rev      int64
	loaded   bool
	timeline map[int64][]int64
}

// timelinePartners returns owner IDs whose libraries are shown in userID's main timeline.
func (s *Service) timelinePartners(ctx context.Context, userID int64) []int64 {
	var rev int64
	if err := s.r.QueryRowContext(ctx, `SELECT n FROM native_rev WHERE id=1`).Scan(&rev); err != nil {
		return nil
	}
	s.partners.mu.Lock()
	if s.partners.loaded && s.partners.rev == rev {
		out := s.partners.timeline[userID]
		s.partners.mu.Unlock()
		return out
	}
	s.partners.mu.Unlock()

	rows, err := s.r.QueryContext(ctx, `SELECT partner_id, owner_id FROM native_partners WHERE show_in_timeline=1 ORDER BY owner_id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	m := map[int64][]int64{}
	for rows.Next() {
		var pid, oid int64
		if rows.Scan(&pid, &oid) == nil {
			m[pid] = append(m[pid], oid)
		}
	}
	s.partners.mu.Lock()
	if !s.partners.loaded || rev >= s.partners.rev {
		s.partners.rev, s.partners.loaded, s.partners.timeline = rev, true, m
	}
	out := s.partners.timeline[userID]
	s.partners.mu.Unlock()
	return out
}

// Partners returns who this person shares their library with and who shares with them.
func (l *Lib) Partners(ctx context.Context) (*Partners, error) {
	out := &Partners{SharingWith: []Partner{}, SharedBy: []Partner{}}
	rows, err := l.s.r.QueryContext(ctx, `SELECT u.email, COALESCE(u.name,''), p.show_in_timeline, p.created_at
		FROM native_partners p JOIN users u ON u.id = p.partner_id
		WHERE p.owner_id = ? ORDER BY lower(u.name), lower(u.email)`, l.u.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p Partner
		if err := rows.Scan(&p.Email, &p.Name, &p.ShowInTimeline, &p.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		out.SharingWith = append(out.SharingWith, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = l.s.r.QueryContext(ctx, `SELECT u.email, COALESCE(u.name,''), p.show_in_timeline, p.created_at
		FROM native_partners p JOIN users u ON u.id = p.owner_id
		WHERE p.partner_id = ? ORDER BY lower(u.name), lower(u.email)`, l.u.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p Partner
		if err := rows.Scan(&p.Email, &p.Name, &p.ShowInTimeline, &p.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		out.SharedBy = append(out.SharedBy, p)
	}
	rows.Close()
	return out, rows.Err()
}

// AddPartner shares this person's library (non-trashed, non-archived, non-locked photos) with email.
func (l *Lib) AddPartner(ctx context.Context, email string) (*Partner, error) {
	email = strings.TrimSpace(email)
	var uid int64
	var actualEmail, name string
	err := l.s.qr(ctx, `SELECT id, email, COALESCE(name,'') FROM users WHERE lower(email)=lower(?)`, email).Scan(&uid, &actualEmail, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.Errorf(library.ErrInvalid, "nobody with that email uses Pocket Photos here")
	}
	if err != nil {
		return nil, err
	}
	if uid == l.u.ID {
		return nil, library.Errorf(library.ErrInvalid, "you can't share your library with yourself")
	}
	now := l.s.stamp()
	if _, err := l.s.w.ExecContext(ctx, `INSERT INTO native_partners(owner_id, partner_id, show_in_timeline, created_at)
		VALUES(?,?,0,?) ON CONFLICT(owner_id, partner_id) DO NOTHING`, l.u.ID, uid, now); err != nil {
		return nil, err
	}
	return &Partner{Email: actualEmail, Name: name, CreatedAt: now}, nil
}

// SetPartnerTimeline lets the receiving partner toggle whether email's photos appear in their own timeline.
func (l *Lib) SetPartnerTimeline(ctx context.Context, email string, show bool) error {
	var ownerID int64
	err := l.s.qr(ctx, `SELECT id FROM users WHERE lower(email)=lower(?)`, strings.TrimSpace(email)).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return library.ErrNotFound
	}
	if err != nil {
		return err
	}
	res, err := l.s.w.ExecContext(ctx, `UPDATE native_partners SET show_in_timeline=? WHERE owner_id=? AND partner_id=?`, show, ownerID, l.u.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return library.ErrNotFound
	}
	return nil
}

// RemovePartner stops a library share: direction "out" stops sharing yours with email;
// direction "in" removes email's library from yours.
func (l *Lib) RemovePartner(ctx context.Context, email, direction string) error {
	var otherID int64
	err := l.s.qr(ctx, `SELECT id FROM users WHERE lower(email)=lower(?)`, strings.TrimSpace(email)).Scan(&otherID)
	if errors.Is(err, sql.ErrNoRows) {
		return library.ErrNotFound
	}
	if err != nil {
		return err
	}
	var res sql.Result
	if direction == "in" {
		res, err = l.s.w.ExecContext(ctx, `DELETE FROM native_partners WHERE owner_id=? AND partner_id=?`, otherID, l.u.ID)
	} else {
		res, err = l.s.w.ExecContext(ctx, `DELETE FROM native_partners WHERE owner_id=? AND partner_id=?`, l.u.ID, otherID)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return library.ErrNotFound
	}
	return nil
}
