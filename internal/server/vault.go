package server

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
)

// PIN-protected locked folder (Pocket library):
//
//	GET  /api/v1/photos/locked/status                 {has_pin, unlocked}
//	POST /api/v1/photos/locked/pin    {current_pin?, pin}  set/change PIN and unlock
//	POST /api/v1/photos/locked/unlock {pin}           unlock for 30 min (sets HttpOnly cookie)
//	POST /api/v1/photos/locked/lock                   lock immediately (clears cookie)
//	POST /api/v1/photos/assets/lock   {ids}           move assets to locked folder
//	POST /api/v1/photos/assets/unlock {ids}           restore assets from locked folder

const (
	vaultCookieName = "pp_vault"
	vaultSessionTTL = 30 * time.Minute
	vaultTriesMax   = 5
	vaultTriesWin   = 15 * time.Minute
)

var vaultTries = struct {
	sync.Mutex
	m map[int64]*tries
}{m: map[int64]*tries{}}

func vaultTry(userID int64) (allowed bool, ok func()) {
	vaultTries.Lock()
	defer vaultTries.Unlock()
	now := time.Now()
	for k, t := range vaultTries.m {
		if now.Sub(t.since) > vaultTriesWin {
			delete(vaultTries.m, k)
		}
	}
	t := vaultTries.m[userID]
	if t != nil && t.n >= vaultTriesMax {
		return false, nil
	}
	if t == nil {
		t = &tries{since: now}
		vaultTries.m[userID] = t
	}
	t.n++
	return true, func() {
		vaultTries.Lock()
		defer vaultTries.Unlock()
		delete(vaultTries.m, userID)
	}
}

// withVault checks the pp_vault cookie on /api/v1/photos/* requests and marks
// the request context unlocked when valid for the signed-in user.
func (s *Server) withVault(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.native != nil && s.driver() == library.DriverNative {
			if u := userFrom(r.Context()); u != nil {
				if c, err := r.Cookie(vaultCookieName); err == nil && c.Value != "" {
					nl := s.native.For(native.User{ID: u.ID, Email: u.Email, Name: u.Name})
					if nl.VaultTokenValid(r.Context(), c.Value) {
						r = r.WithContext(native.WithVaultUnlocked(r.Context()))
					}
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) setVaultCookie(w http.ResponseWriter, r *http.Request, val string, exp time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     vaultCookieName,
		Value:    val,
		Path:     "/api/v1/photos",
		Expires:  exp,
		HttpOnly: true,
		Secure:   s.cfg.SecureCookies || strings.HasPrefix(s.cfg.BaseURL, "https://") || r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) handleVaultStatus(w http.ResponseWriter, r *http.Request) {
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	has, err := nl.HasVaultPIN(r.Context())
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]bool{
		"has_pin":  has,
		"unlocked": has && native.VaultUnlocked(r.Context()),
	})
}

func (s *Server) handleVaultSetPIN(w http.ResponseWriter, r *http.Request) {
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	var in struct {
		CurrentPIN string `json:"current_pin"`
		PIN        string `json:"pin"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid request")
		return
	}
	if err := nl.SetVaultPIN(r.Context(), in.CurrentPIN, in.PIN); err != nil {
		s.libFail(w, r, err)
		return
	}
	until := time.Now().Add(vaultSessionTTL)
	if tok, err := nl.VaultToken(r.Context(), until); err == nil {
		s.setVaultCookie(w, r, tok, until)
	}
	writeJSON(w, 200, map[string]bool{"ok": true, "has_pin": true, "unlocked": true})
}

func (s *Server) handleVaultUnlock(w http.ResponseWriter, r *http.Request) {
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	u := userFrom(r.Context())
	allowed, right := vaultTry(u.ID)
	if !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(vaultTriesWin.Seconds())))
		writeErr(w, 429, "too many wrong PINs; try again in 15 minutes")
		return
	}
	var in struct {
		PIN string `json:"pin"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid request")
		return
	}
	ok, err := nl.VerifyVaultPIN(r.Context(), in.PIN)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	if !ok {
		writeErr(w, 401, "that PIN is not right")
		return
	}
	right()
	until := time.Now().Add(vaultSessionTTL)
	tok, err := nl.VaultToken(r.Context(), until)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	s.setVaultCookie(w, r, tok, until)
	writeJSON(w, 200, map[string]bool{"ok": true, "unlocked": true})
}

func (s *Server) handleVaultLock(w http.ResponseWriter, r *http.Request) {
	s.setVaultCookie(w, r, "", time.Unix(0, 0))
	writeJSON(w, 200, map[string]bool{"ok": true, "unlocked": false})
}

func (s *Server) handleLibLockAssets(w http.ResponseWriter, r *http.Request) {
	ids := idList(w, r, nil)
	if ids == nil {
		return
	}
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	n, err := nl.LockAssets(r.Context(), ids)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]int{"locked": n})
}

func (s *Server) handleLibUnlockAssets(w http.ResponseWriter, r *http.Request) {
	ids := idList(w, r, nil)
	if ids == nil {
		return
	}
	nl := s.nativeLib(w, r)
	if nl == nil {
		return
	}
	n, err := nl.UnlockAssets(r.Context(), ids)
	if err != nil {
		s.libFail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]int{"unlocked": n})
}
