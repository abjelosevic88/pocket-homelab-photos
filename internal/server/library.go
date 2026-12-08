package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/immich"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// The seam (internal/library): every route here, Pocket Core's tools, the
// linked apps, Search, Day and Hub reach the library only through a
// library.Library, whichever driver is behind it. The Immich driver is reached
// with the person's own connection (immich.go: a stored key or session, the
// bundled account, or the URL and key Pocket Core gives for them, checked
// fresh on every request).

var errNoNative = errors.New("the Pocket library isn't open (LIBRARY_DIR)")

// driver is where this install keeps its library: the driver a switch chose
// (Settings → Library), else LIBRARY_DRIVER, else the one the install started with.
func (s *Server) driver() string {
	if d := s.drv.Load(); d != nil {
		return *d
	}
	if d := s.cfg.LibraryDriver; d != "" {
		return d
	}
	if s.cfg.ImmichBundled != "" {
		return library.DriverImmichBundled
	}
	return library.DriverImmichExternal
}

// setDriver switches the library the whole install uses (a move's cutover).
func (s *Server) setDriver(d string) { s.drv.Store(&d) }

// immichSide is the Immich driver connections are made for: the active one, else
// the Immich a move goes to or came from.
func (s *Server) immichSide() string {
	if d := s.driver(); library.IsImmich(d) {
		return d
	}
	if d := s.otherImmich.Load(); d != nil {
		return *d
	}
	return ""
}

// immichURL is the address of the Immich people's connections go to:
// IMMICH_URL, or the one a move to "Immich I already run" gave.
func (s *Server) immichURL() string {
	if s.immichSide() == library.DriverImmichExternal {
		if u := s.store.KV(context.Background(), store.KVLibraryImmichURL); u != "" {
			return u
		}
	}
	return s.cfg.ImmichURL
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
		if s.native == nil || u == nil {
			return nil, errNoNative
		}
		return s.native.For(native.User{ID: u.ID, Email: u.Email, Name: u.Name}), nil
	}
	c, err := s.connection(ctx, u)
	if err != nil {
		return nil, err
	}
	return s.immichLib(c), nil
}

func (s *Server) immichLib(c *connection) *immich.Lib {
	return s.immichLibAs(c, s.driver())
}

// immichLibAs opens a person's Immich library as the given driver (a move's target or old library).
func (s *Server) immichLibAs(c *connection, driver string) *immich.Lib {
	return immich.New(immich.Conn{Base: c.Base, Public: c.Public, Secret: c.Secret, Session: c.Kind == "session", Driver: driver}, s.http, s.idMap()).
		WithAdmin(s.immichAdminAuth)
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

// openNative opens the Pocket library (LIBRARY_DRIVER=native) and starts its jobs.
func (s *Server) openNative(ctx context.Context) error {
	tz, err := time.LoadLocation(s.cfg.Timezone)
	if err != nil {
		tz = time.UTC
	}
	svc, err := native.Open(native.Options{Dir: s.cfg.LibraryDir, W: s.store.DB, R: s.store.Read, Log: s.log, Timezone: tz, TrashFor: s.cfg.TrashFor,
		Workers:   native.Workers{Metadata: s.cfg.NativeMetaJobs, Thumbnail: s.cfg.NativeThumbJobs, Video: s.cfg.NativeVideoJobs},
		Video:     native.VideoOptions{Height: s.cfg.NativeVideoMax, Accel: s.cfg.NativeVideoAccel},
		PublicURL: s.cfg.BaseURL, ShareURL: s.cfg.ShareURL, LinkKey: s.linkKey()})
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	s.native, s.nativeStop = svc, stop
	s.connectML(svc)
	svc.Start(ctx)
	go func() {
		<-ctx.Done()
		svc.Close()
	}()
	return nil
}

// closeNative stops the Pocket library's jobs (before it is opened in another folder).
func (s *Server) closeNative() {
	if s.nativeStop != nil {
		s.nativeStop()
	}
	s.native, s.nativeStop = nil, nil
}
