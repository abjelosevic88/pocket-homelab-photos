package native

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// viewCache keeps answers that walk every photo of a person (the month list,
// the photos a smart search may rank) until the catalog changes. native_rev
// counts the changes that matter (triggers, migration 0012); one read of it
// tells whether a kept answer still holds. At 100,000 photos the month list
// took about 120 ms and the visible photos as long again on every page load
// and every smart search; now that is paid once per change.
type viewCache struct {
	mu      sync.Mutex
	rev     int64
	visible map[string][]string
	months  map[string]monthCounts // not emptied on a change: brought up to date (Timeline)
}

// monthCounts is a month list as of a catalog count.
type monthCounts struct {
	rev    int64
	counts map[string]int // "2024-06" → photos
}

// buckets is the month list, newest first.
func (m monthCounts) buckets() []library.Bucket {
	out := make([]library.Bucket, 0, len(m.counts))
	for k, n := range m.counts {
		out = append(out, library.Bucket{Date: k + "-01", Count: n})
	}
	slices.SortFunc(out, func(a, b library.Bucket) int { return strings.Compare(b.Date, a.Date) })
	return out
}

// viewKeep is how many month lists are kept (a person has a few: the
// timeline, an album, a person, the favourites); a quarter as many lists of
// visible photos.
const viewKeep = 32

// viewsFor is the cache for a query's where and the count of catalog changes
// it depends on (face changes too when it filters by person); ok=false when
// that can't be read (then ask the catalog).
func (s *Service) viewsFor(ctx context.Context, where string) (c *viewCache, rev int64, ok bool) {
	c, q := &s.views, `SELECT n FROM native_rev WHERE id=1`
	if strings.Contains(where, "native_faces") {
		// the sum of two counts that only grow only grows
		c, q = &s.personViews, `SELECT SUM(n) FROM native_rev`
	}
	if err := s.r.QueryRowContext(ctx, q).Scan(&rev); err != nil {
		return nil, 0, false
	}
	return c, rev, true
}

func viewKey(where string, args []any) string {
	var b strings.Builder
	b.WriteString(where)
	for _, a := range args {
		b.WriteByte(0)
		fmt.Fprint(&b, a)
	}
	return b.String()
}

// at moves the visible photos on to rev (emptied when the catalog moved on);
// false for a rev older than the one kept (a reader that started before a
// change).
func (c *viewCache) at(rev int64) bool {
	if rev < c.rev {
		return false
	}
	if rev > c.rev || c.visible == nil {
		c.rev, c.visible = rev, map[string][]string{}
	}
	return true
}

func (c *viewCache) getMonths(key string) (monthCounts, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.months[key]
	return m, ok
}

// putMonths keeps m unless a newer list is kept already (its map is the
// cache's from now on: not to be changed).
func (c *viewCache) putMonths(key string, m monthCounts) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.months[key]; ok && old.rev > m.rev {
		return
	}
	if c.months == nil || len(c.months) >= viewKeep {
		c.months = map[string]monthCounts{}
	}
	c.months[key] = m
}

func (c *viewCache) getVisible(rev int64, key string) ([]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at(rev) {
		return nil, false
	}
	v, ok := c.visible[key]
	return v, ok
}

func (c *viewCache) putVisible(rev int64, key string, ids []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at(rev) {
		return
	}
	if len(c.visible) >= viewKeep/4 { // these are big (an ID per photo)
		clear(c.visible)
	}
	c.visible[key] = ids
}

// logKept is how many changes native_rev_log keeps (its trim trigger).
const logKept = 20000

// changedMonths are the months changes since..now touched; all=true when
// that can't be told (a change of no one month, a log trimmed past since, or
// so many months that counting all is as quick).
func (s *Service) changedMonths(ctx context.Context, since, now int64) (months []string, all bool) {
	if now-since >= logKept {
		return nil, true
	}
	rows, err := s.r.QueryContext(ctx, `SELECT DISTINCT month FROM native_rev_log WHERE rev > ? AND rev <= ?`, since, now)
	if err != nil {
		return nil, true
	}
	defer rows.Close()
	for rows.Next() {
		var m string
		if rows.Scan(&m) != nil || m == "" {
			return nil, true
		}
		months = append(months, m)
		if len(months) > 120 {
			return nil, true
		}
	}
	if rows.Err() != nil {
		return nil, true
	}
	return months, false
}
