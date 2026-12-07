package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mover"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// DryRunOptions are a dry-run move: the install's library is copied into a
// Pocket library of its own (TargetDir: photos.db and library/), checked, and
// nothing about the install changes.
type DryRunOptions struct {
	TargetDir string
	Users     []string // emails; none: everyone
	mover.Options
}

// PrepareForMove readies the server to read its library without serving
// (the key that opens stored connections, the ID map). Core isn't started:
// a Core-supplied connection is asked for as the running app asks for it.
func (s *Server) PrepareForMove(ctx context.Context) error {
	if err := s.loadSecretKey(); err != nil {
		return err
	}
	ids, err := s.store.IDs(ctx)
	if err != nil {
		return err
	}
	s.ids = ids
	s.resolveDriver(ctx, false)
	return nil
}

// DryRunMove copies every person's Immich library into a new Pocket library and reports per person.
func (s *Server) DryRunMove(ctx context.Context, o DryRunOptions) ([]*mover.Report, error) {
	if !library.IsImmich(s.driver()) {
		return nil, fmt.Errorf("this install already uses the %s library: a dry run moves an Immich library into a Pocket library", s.driver())
	}
	if o.TargetDir == "" {
		return nil, mover.ErrNoTarget
	}
	target, err := filepath.Abs(o.TargetDir)
	if err != nil {
		return nil, err
	}
	own, _ := filepath.Abs(s.cfg.DataDir)
	if target == own || strings.HasPrefix(own+string(filepath.Separator), target+string(filepath.Separator)) || strings.HasPrefix(target, own+string(filepath.Separator)) {
		return nil, mover.ErrNoTarget
	}
	if err := os.MkdirAll(target, 0o750); err != nil {
		return nil, err
	}
	tst, err := store.Open(filepath.Join(target, "photos.db"), s.log)
	if err != nil {
		return nil, err
	}
	defer tst.Close()
	svc, err := native.Open(native.Options{Dir: filepath.Join(target, "library"), W: tst.DB, R: tst.Read, Log: s.log, Timezone: time.Local})
	if err != nil {
		return nil, err
	}
	defer svc.Close()

	people, err := s.store.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	// everyone has an account in the copy first: albums are shared by email
	accounts := map[string]*store.User{}
	for _, u := range people {
		tu, err := tst.GetUserByEmail(ctx, u.Email)
		if err != nil {
			tu = &store.User{Email: u.Email, Name: u.Name, Role: u.Role}
			if err := tst.CreateUser(ctx, tu); err != nil {
				return nil, fmt.Errorf("account for %s in the copy: %w", u.Email, err)
			}
		}
		accounts[strings.ToLower(u.Email)] = tu
	}
	want := map[string]bool{}
	for _, e := range o.Users {
		want[strings.ToLower(strings.TrimSpace(e))] = true
	}
	var out []*mover.Report
	for i := range people {
		u := &people[i]
		if len(want) > 0 && !want[strings.ToLower(u.Email)] {
			continue
		}
		src, err := s.library(ctx, u)
		if err != nil {
			r := &mover.Report{Person: u.Email, From: s.driver(), To: library.DriverNative, Exceptions: []mover.Exception{{Kind: "person", Name: u.Email,
				Reason: "no library to read: " + err.Error()}}}
			out = append(out, r)
			continue
		}
		tu := accounts[strings.ToLower(u.Email)]
		dst := svc.For(native.User{ID: tu.ID, Email: tu.Email, Name: tu.Name})
		r, err := mover.Person(ctx, u.Email, src, dst, o.Options)
		if r != nil {
			out = append(out, r)
		}
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return out, err
			}
			if r == nil {
				out = append(out, &mover.Report{Person: u.Email, From: s.driver(), To: library.DriverNative, Exceptions: []mover.Exception{{Kind: "person", Name: u.Email, Reason: err.Error()}}})
			}
		}
	}
	return out, nil
}
