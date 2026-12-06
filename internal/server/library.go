package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/immich"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// The seam (internal/library): every route here, Pocket Core's tools, the
// linked apps, Search, Day and Hub reach the library only through a
// library.Library, whichever driver is behind it. The Immich driver is reached
// with the person's own connection (immich.go: a stored key or session, the
// bundled account, or the URL and key Pocket Core gives for them, checked
// fresh on every request).

var errNoNative = errors.New("the Pocket library isn't available in this version yet")

// driver is where this install keeps its library (LIBRARY_DRIVER).
func (s *Server) driver() string {
	if d := s.cfg.LibraryDriver; d != "" {
		return d
	}
	if s.cfg.ImmichBundled != "" {
		return library.DriverImmichBundled
	}
	return library.DriverImmichExternal
}

func (s *Server) idMap() library.IDMap {
	if s.ids == nil {
		return library.Identity{}
	}
	return s.ids
}

// library opens the person's library. An error is in words for them; noLibrary
// says whether it only means they have none yet.
func (s *Server) library(ctx context.Context, u *store.User) (library.Library, error) {
	if s.openLibrary != nil {
		return s.openLibrary(ctx, u)
	}
	if !library.IsImmich(s.driver()) {
		return nil, errNoNative
	}
	c, err := s.connection(ctx, u)
	if err != nil {
		return nil, err
	}
	return s.immichLib(c), nil
}

func (s *Server) immichLib(c *connection) *immich.Lib {
	return immich.New(immich.Conn{Base: c.Base, Public: c.Public, Secret: c.Secret, Session: c.Kind == "session", Driver: s.driver()}, s.http, s.idMap())
}

// fingerprint names a person's way into their library, so what is kept for
// them (the widget) is dropped when it changes.
func fingerprint(l library.Library) string {
	key := l.Driver() + "\x00" + l.Instance()
	if im, ok := l.(*immich.Lib); ok {
		c := im.Conn()
		key += "\x00" + c.Secret
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// libFail answers a library error the same way on every route: 409 when the
// person has no library (yet), 404, 400, 501 "not_supported", 503 "unavailable".
func (s *Server) libFail(w http.ResponseWriter, r *http.Request, err error) {
	var le *library.Error
	switch {
	case errors.Is(err, context.Canceled):
		return
	case errors.Is(err, library.ErrNotFound):
		writeErr(w, 404, "not found")
	case errors.Is(err, library.ErrNotSupported):
		writeJSON(w, 501, map[string]string{"error": err.Error(), "code": core.PhotoErrNotSupported})
	case errors.Is(err, library.ErrUnavailable):
		writeJSON(w, 503, map[string]string{"error": err.Error(), "code": core.PhotoErrUnavailable})
	case errors.Is(err, library.ErrInvalid):
		writeErr(w, 400, err.Error())
	case errors.As(err, &le):
		writeErr(w, 502, err.Error())
	default:
		// no library to open: not connected, switched off in Core, an Immich address that is wrong
		writeJSON(w, 409, map[string]string{"error": err.Error(), "code": core.PhotoErrNoLibrary})
	}
}

// lib opens the person's library for a route, or answers the error and returns nil.
func (s *Server) lib(w http.ResponseWriter, r *http.Request) library.Library {
	l, err := s.library(r.Context(), userFrom(r.Context()))
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error(), "code": core.PhotoErrNoLibrary})
		return nil
	}
	return l
}
