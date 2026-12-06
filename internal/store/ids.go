package store

import (
	"context"
	"sync"
)

// IDs is the ID map (library_ids) kept in memory: it is read on every call a
// driver makes and is small (one row per moved photo, album, person, stack).
// It implements library.IDMap.
type IDs struct {
	s        *Store
	mu       sync.RWMutex
	toSource map[idKey]string
	toPocket map[idKey]string
}

type idKey struct{ kind, instance, id string }

// IDs loads the ID map.
func (s *Store) IDs(ctx context.Context) (*IDs, error) {
	m := &IDs{s: s, toSource: map[idKey]string{}, toPocket: map[idKey]string{}}
	rows, err := s.DB.QueryContext(ctx, `SELECT kind, instance, source_id, pocket_id FROM library_ids`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, inst, src, pub string
		if err := rows.Scan(&kind, &inst, &src, &pub); err != nil {
			return nil, err
		}
		m.toSource[idKey{kind, inst, pub}] = src
		m.toPocket[idKey{kind, inst, src}] = pub
	}
	return m, rows.Err()
}

// ToSource is the store's ID for a public one (itself when there is no entry).
func (m *IDs) ToSource(kind, instance, pocketID string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if v, ok := m.toSource[idKey{kind, instance, pocketID}]; ok {
		return v
	}
	return pocketID
}

// ToPocket is the public ID for a store's one (itself when there is no entry).
func (m *IDs) ToPocket(kind, instance, sourceID string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if v, ok := m.toPocket[idKey{kind, instance, sourceID}]; ok {
		return v
	}
	return sourceID
}

// Put records that pocketID is sourceID in that store. An identical pair is
// not stored (it is what no entry means).
func (m *IDs) Put(ctx context.Context, kind, instance, pocketID, sourceID string) error {
	if pocketID == sourceID {
		return nil
	}
	_, err := m.s.DB.ExecContext(ctx, `INSERT INTO library_ids(kind,instance,source_id,pocket_id,created_at) VALUES(?,?,?,?,?)
		ON CONFLICT(kind,instance,source_id) DO UPDATE SET pocket_id=excluded.pocket_id`, kind, instance, sourceID, pocketID, Now())
	if err != nil {
		return conflict(err)
	}
	m.mu.Lock()
	m.toSource[idKey{kind, instance, pocketID}] = sourceID
	m.toPocket[idKey{kind, instance, sourceID}] = pocketID
	m.mu.Unlock()
	return nil
}

// Len is how many entries the map has (shown in Settings → Library).
func (m *IDs) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.toPocket)
}
