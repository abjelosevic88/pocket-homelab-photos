package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestWatchScale drops PPHOTOS_WATCH photos in the watched folder (kept there,
// WATCH_AFTER=keep, as the S100 bench did) while something else writes all the
// time (as the import's jobs do), and times the passes until every one is in.
// Off unless PPHOTOS_WATCH is set.
func TestWatchScale(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("PPHOTOS_WATCH"))
	if n <= 0 {
		t.Skip("PPHOTOS_WATCH not set")
	}
	s := nativeServer(t)
	a, _ := phone(t, s, "a@example.com")
	root := t.TempDir()
	s.cfg.WatchDir = root
	s.cfg.WatchAfter = "keep"
	dir := filepath.Join(root, "a@example.com")
	old := time.Now().Add(-time.Minute)
	for i := range n {
		sub := filepath.Join(dir, fmt.Sprintf("%03d", i/1000))
		_ = os.MkdirAll(sub, 0o755)
		p := filepath.Join(sub, fmt.Sprintf("IMG_%06d.JPG", i))
		if err := os.WriteFile(p, append(jpegOf(t, 1), fmt.Sprintf("%08d", i)...), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, old, old)
	}
	// the jobs: a small write every 2 ms on the one writer connection
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	_, _ = s.store.DB.Exec(`CREATE TABLE busy(n INTEGER)`)
	go func() {
		for ctx.Err() == nil {
			_, _ = s.store.DB.Exec(`INSERT INTO busy(n) VALUES(1)`)
			time.Sleep(2 * time.Millisecond)
		}
	}()
	st := newWatchState()
	start := time.Now()
	for pass := 1; ; pass++ {
		p0 := time.Now()
		if err := s.watchPass(context.Background(), st); err != nil {
			t.Fatal(err)
		}
		got := assets(t, s, a.ID)
		t.Logf("pass %d: %s, %d of %d in", pass, time.Since(p0).Round(time.Millisecond), got, n)
		if got == n {
			// and a pass over everything taken already, as every 10 s after
			p0 = time.Now()
			_ = s.watchPass(context.Background(), st)
			t.Logf("all %d in after %s; a pass over them now %s", n, time.Since(start).Round(time.Millisecond), time.Since(p0).Round(time.Millisecond))
			return
		}
		if pass > 6 {
			t.Fatalf("only %d of %d after %d passes", got, n, pass)
		}
	}
}
