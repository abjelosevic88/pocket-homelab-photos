package native

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"golang.org/x/crypto/bcrypt"
)

// Locked folder (PIN-protected vault): photos marked locked=1 are hidden from
// the timeline, search, albums, memories, map, people, duplicates, partner
// sharing and public links. Only the owner with an unlocked vault session can
// list, view or restore them.

type vaultCtxKey struct{}

// WithVaultUnlocked marks ctx as having passed the owner's locked-folder PIN check.
func WithVaultUnlocked(ctx context.Context) context.Context {
	return context.WithValue(ctx, vaultCtxKey{}, true)
}

// VaultUnlocked reports whether ctx is allowed to read the owner's locked photos.
func VaultUnlocked(ctx context.Context) bool {
	v, _ := ctx.Value(vaultCtxKey{}).(bool)
	return v
}

const (
	minVaultPIN = 4
	maxVaultPIN = 32
)

// HasVaultPIN says whether this user has configured a locked-folder PIN.
func (l *Lib) HasVaultPIN(ctx context.Context) (bool, error) {
	var n int
	err := l.s.qr(ctx, `SELECT COUNT(1) FROM native_vault_pins WHERE user_id=?`, l.u.ID).Scan(&n)
	return n > 0, err
}

func (l *Lib) vaultPINHash(ctx context.Context) (string, error) {
	var h string
	err := l.s.qr(ctx, `SELECT pin_hash FROM native_vault_pins WHERE user_id=?`, l.u.ID).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return h, err
}

// SetVaultPIN sets or changes the user's locked-folder PIN. If one is already set,
// currentPIN must match it.
func (l *Lib) SetVaultPIN(ctx context.Context, currentPIN, newPIN string) error {
	if len(newPIN) < minVaultPIN || len(newPIN) > maxVaultPIN {
		return library.Errorf(library.ErrInvalid, fmt.Sprintf("PIN must be %d to %d characters", minVaultPIN, maxVaultPIN))
	}
	existing, err := l.vaultPINHash(ctx)
	if err != nil {
		return err
	}
	if existing != "" {
		if bcrypt.CompareHashAndPassword([]byte(existing), []byte(currentPIN)) != nil {
			return library.Errorf(library.ErrInvalid, "current PIN is not right")
		}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPIN), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = l.s.w.ExecContext(ctx, `INSERT INTO native_vault_pins(user_id, pin_hash, updated_at) VALUES(?,?,?)
		ON CONFLICT(user_id) DO UPDATE SET pin_hash=excluded.pin_hash, updated_at=excluded.updated_at`,
		l.u.ID, string(hash), l.s.stamp())
	return err
}

// VerifyVaultPIN checks pin against the user's stored PIN hash.
func (l *Lib) VerifyVaultPIN(ctx context.Context, pin string) (bool, error) {
	existing, err := l.vaultPINHash(ctx)
	if err != nil {
		return false, err
	}
	if existing == "" || len(pin) > maxVaultPIN {
		return false, nil
	}
	return bcrypt.CompareHashAndPassword([]byte(existing), []byte(pin)) == nil, nil
}

// VaultToken returns a signed cookie value valid until until, bound to the user and current PIN hash.
func (l *Lib) VaultToken(ctx context.Context, until time.Time) (string, error) {
	if len(l.s.linkKey) < 16 {
		return "", library.Errorf(library.ErrNotSupported, "locked folder needs the server's secret key")
	}
	h, err := l.vaultPINHash(ctx)
	if err != nil || h == "" {
		return "", library.Errorf(library.ErrInvalid, "set a PIN first")
	}
	exp := strconv.FormatInt(until.Unix(), 10)
	return exp + "." + base64.RawURLEncoding.EncodeToString(l.s.vaultMAC(l.u.ID, h, exp)), nil
}

// VaultTokenValid verifies a signed cookie value against the user's current PIN hash and expiry.
func (l *Lib) VaultTokenValid(ctx context.Context, token string) bool {
	if len(l.s.linkKey) < 16 || token == "" {
		return false
	}
	exp, mac, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	n, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || !l.s.now().Before(time.Unix(n, 0)) {
		return false
	}
	h, err := l.vaultPINHash(ctx)
	if err != nil || h == "" {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(mac)
	return err == nil && hmac.Equal(got, l.s.vaultMAC(l.u.ID, h, exp))
}

func (s *Service) vaultMAC(userID int64, pinHash, exp string) []byte {
	m := hmac.New(sha256.New, s.linkKey)
	m.Write([]byte("pocket-photos vault unlock v1\x00" + strconv.FormatInt(userID, 10) + "\x00" + pinHash + "\x00" + exp))
	return m.Sum(nil)
}

// LockAssets moves the owner's non-trashed assets into their locked folder,
// removing them from shared albums and shared links. Requires a PIN to be set.
func (l *Lib) LockAssets(ctx context.Context, ids []string) (int, error) {
	has, err := l.HasVaultPIN(ctx)
	if err != nil {
		return 0, err
	}
	if !has {
		return 0, library.Errorf(library.ErrInvalid, "set a locked folder PIN first")
	}
	resolved := l.s.resolve(ctx, ids)
	if len(resolved) == 0 {
		return 0, nil
	}
	tx, err := l.s.w.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	count := 0
	for _, id := range resolved {
		res, err := tx.ExecContext(ctx, `UPDATE native_assets SET locked=1 WHERE owner_id=? AND trashed_at IS NULL AND (id=? OR live_of=?)`, l.u.ID, id, id)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			count++
			// Never keep a locked photo in any album or shared link.
			if _, err := tx.ExecContext(ctx, `DELETE FROM native_album_assets WHERE asset_id=?`, id); err != nil {
				return 0, err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM native_link_assets WHERE asset_id=?`, id); err != nil {
				return 0, err
			}
		}
	}
	return count, tx.Commit()
}

// UnlockAssets moves assets out of the owner's locked folder back to the main library.
// Requires an unlocked vault context.
func (l *Lib) UnlockAssets(ctx context.Context, ids []string) (int, error) {
	if !VaultUnlocked(ctx) {
		return 0, library.Errorf(library.ErrInvalid, "unlock the locked folder first")
	}
	resolved := l.s.resolve(ctx, ids)
	if len(resolved) == 0 {
		return 0, nil
	}
	tx, err := l.s.w.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	count := 0
	for _, id := range resolved {
		res, err := tx.ExecContext(ctx, `UPDATE native_assets SET locked=0 WHERE owner_id=? AND locked=1 AND (id=? OR live_of=?)`, l.u.ID, id, id)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			count++
		}
	}
	return count, tx.Commit()
}
