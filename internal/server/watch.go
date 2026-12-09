package server

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// The watched folder (WATCH_DIR): every person has a folder in it named by
// their email (or username), and whatever photo or video lands there (from
// FolderSync, Syncthing, a camera's Wi-Fi upload, a scanner) is taken into
// their library, whichever driver is behind. A file is taken only once it has
// stopped changing (the same size and date on two passes, and a little
// while old), so a copy still on its way is never taken half.
//
// Afterwards (WATCH_AFTER): "move" puts it under .imported/ in the same folder
// (the default), "delete" removes it, "keep" leaves it where it is (it is
// remembered and not taken again unless it changes).

type watchSeen struct {
	size  int64
	mtime time.Time
}

// watchState remembers what each pass saw, to know what stopped changing,
// and what was taken already (WATCH_AFTER=keep leaves it there): at 100,000
// files a pass used to ask the catalog about each of them, on the connection
// the import writes with, and the import crawled (docs/benchmark.md, S100).
type watchState struct {
	mu     sync.Mutex
	last   map[string]watchSeen
	warned map[string]bool
	taken  map[string]watchKept // nil until read from watch_files
}

// watchKept is a file taken already, as it was then.
type watchKept struct {
	size  int64
	mtime string
}

func newWatchState() *watchState {
	return &watchState{last: map[string]watchSeen{}, warned: map[string]bool{}}
}

const watchSettle = 20 * time.Second

// watchTakers is how many files are taken at once (reading and hashing one
// while another is written).
const watchTakers = 4

func (s *Server) watchLoop(ctx context.Context) {
	st := newWatchState()
	s.log.Info("watched folder", "dir", s.cfg.WatchDir, "after", s.cfg.WatchAfter, "every", s.cfg.WatchEvery)
	for {
		if paused, _ := s.writesPaused(); paused {
			// a switch between libraries: the files wait in the folder
		} else if err := s.watchPass(ctx, st); err != nil && ctx.Err() == nil {
			s.log.Warn("watched folder", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.cfg.WatchEvery):
		}
	}
}

// watchPass looks through the folder once.
func (s *Server) watchPass(ctx context.Context, st *watchState) error {
	root := s.cfg.WatchDir
	ents, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	if err := s.watchLoadTaken(ctx, st); err != nil {
		return err
	}
	type settled struct {
		u        *store.User
		abs, rel string
		info     fs.FileInfo
	}
	var todo []settled
	seen := map[string]watchSeen{}
	for _, ent := range ents {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		u := s.watchUser(ctx, ent.Name())
		if u == nil {
			st.mu.Lock()
			if !st.warned[ent.Name()] {
				st.warned[ent.Name()] = true
				s.log.Warn("watched folder: no one has this email or username; the folder is left alone", "folder", ent.Name())
			}
			st.mu.Unlock()
			continue
		}
		base := filepath.Join(root, ent.Name())
		_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil || ctx.Err() != nil {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if p != base && (strings.HasPrefix(name, ".") || name == "@eaDir" || name == "#recycle") {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasPrefix(name, ".") || !d.Type().IsRegular() || partial(name) || !mediaFile(name) {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			now := watchSeen{info.Size(), info.ModTime()}
			seen[rel] = now
			st.mu.Lock()
			prev, had := st.last[rel]
			kept, taken := st.taken[rel]
			st.mu.Unlock()
			if taken && kept.size == info.Size() && kept.mtime == store.FormatTime(info.ModTime()) {
				return nil // taken already, unchanged
			}
			if !had || prev != now || time.Since(info.ModTime()) < watchSettle || info.Size() == 0 {
				return nil // still arriving (or new): next pass
			}
			todo = append(todo, settled{u, p, rel, info})
			return nil
		})
	}
	st.mu.Lock()
	st.last = seen
	for p := range st.taken {
		if _, ok := seen[p]; !ok {
			delete(st.taken, p) // moved away or gone: asked again if it comes back
		}
	}
	st.mu.Unlock()

	next := make(chan settled)
	var wg sync.WaitGroup
	for range min(watchTakers, len(todo)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range next {
				s.watchTake(ctx, st, f.u, f.abs, f.rel, f.info)
			}
		}()
	}
	for _, f := range todo {
		if ctx.Err() != nil {
			break
		}
		next <- f
	}
	close(next)
	wg.Wait()
	return nil
}

// watchLoadTaken reads what was taken already (once).
func (s *Server) watchLoadTaken(ctx context.Context, st *watchState) error {
	st.mu.Lock()
	loaded := st.taken != nil
	st.mu.Unlock()
	if loaded {
		return nil
	}
	rows, err := s.store.Read.QueryContext(ctx, `SELECT path, size, mtime FROM watch_files WHERE asset_id <> ''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	taken := map[string]watchKept{}
	for rows.Next() {
		var p string
		var k watchKept
		if err := rows.Scan(&p, &k.size, &k.mtime); err != nil {
			return err
		}
		taken[p] = k
	}
	if err := rows.Err(); err != nil {
		return err
	}
	st.mu.Lock()
	st.taken = taken
	st.mu.Unlock()
	return nil
}

// partial says whether a name is a file still being copied by a sync app.
func partial(name string) bool {
	l := strings.ToLower(name)
	for _, suf := range []string{".part", ".partial", ".tmp", ".crdownload", ".download", ".syncthing", "~", ".!sync", ".filepart"} {
		if strings.HasSuffix(l, suf) {
			return true
		}
	}
	return strings.HasPrefix(l, "~$") || strings.HasPrefix(l, ".syncthing.")
}

func (s *Server) watchUser(ctx context.Context, folder string) *store.User {
	f := strings.ToLower(strings.TrimSpace(folder))
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		return nil
	}
	for i := range users {
		u := &users[i]
		if strings.EqualFold(u.Email, f) || (u.Username != "" && strings.EqualFold(u.Username, f)) {
			return u
		}
	}
	return nil
}

// watchTake takes one settled file into the person's library.
func (s *Server) watchTake(ctx context.Context, st *watchState, u *store.User, abs, rel string, info fs.FileInfo) {
	mtime := store.FormatTime(info.ModTime())
	var size int64
	var oldM, asset, failed, when string
	err := s.store.Read.QueryRowContext(ctx, `SELECT size, mtime, asset_id, error, imported_at FROM watch_files WHERE path=?`, rel).Scan(&size, &oldM, &asset, &failed, &when)
	if err == nil && size == info.Size() && oldM == mtime {
		if asset != "" {
			return // taken already (WATCH_AFTER=keep)
		}
		if t := store.ParseTime(when); time.Since(t) < time.Hour {
			return // failed lately: try again in a while
		}
	}
	record := func(id, msg string) {
		_, _ = s.store.DB.ExecContext(context.WithoutCancel(ctx), `INSERT INTO watch_files(path, user_id, size, mtime, asset_id, error, imported_at) VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(path) DO UPDATE SET user_id=excluded.user_id, size=excluded.size, mtime=excluded.mtime, asset_id=excluded.asset_id,
			error=excluded.error, imported_at=excluded.imported_at`, rel, u.ID, info.Size(), mtime, id, msg, store.Now())
	}
	l, err := s.library(ctx, u)
	if err != nil {
		record("", err.Error())
		return
	}
	f, err := os.Open(abs)
	if err != nil {
		record("", err.Error())
		return
	}
	up, err := l.Upload(ctx, library.Upload{Name: path.Base(rel), Body: f, Modified: info.ModTime(), Taken: info.ModTime()})
	f.Close()
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("watched folder: not taken", "path", rel, "error", err)
			record("", err.Error())
		}
		return
	}
	// a file that changed while it was read is taken again on a later pass (and is then a duplicate or a new photo)
	if now, err := os.Stat(abs); err != nil || now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime()) {
		return
	}
	record(up.ID, "")
	st.mu.Lock()
	if st.taken != nil {
		st.taken[rel] = watchKept{info.Size(), mtime}
	}
	st.mu.Unlock()
	s.log.Info("watched folder", "user", u.Email, "path", rel, "id", up.ID, "duplicate", up.Duplicate, "driver", s.driver())
	switch s.cfg.WatchAfter {
	case "delete":
		if err := os.Remove(abs); err != nil {
			s.log.Warn("watched folder: remove", "path", rel, "error", err)
		}
	case "move":
		parts := strings.SplitN(rel, "/", 2)
		if len(parts) != 2 {
			return
		}
		dst := filepath.Join(s.cfg.WatchDir, parts[0], ".imported", filepath.FromSlash(parts[1]))
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			s.log.Warn("watched folder: move", "path", rel, "error", err)
			return
		}
		if _, err := os.Stat(dst); err == nil {
			dst = strings.TrimSuffix(dst, filepath.Ext(dst)) + "+" + time.Now().Format("20060102150405") + filepath.Ext(dst)
		}
		if err := os.Rename(abs, dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.log.Warn("watched folder: move", "path", rel, "error", err)
		}
	}
}
