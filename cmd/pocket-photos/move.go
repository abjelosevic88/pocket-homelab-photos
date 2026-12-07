package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/immich"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mover"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/server"
)

// runMove: pocket-photos move -to native -dry-run -target DIR …
func runMove(args []string) {
	fs := flag.NewFlagSet("move", flag.ExitOnError)
	to := fs.String("to", "native", "the library to move to (native)")
	dry := fs.Bool("dry-run", false, "copy into -target and check; the install keeps its library")
	target := fs.String("target", "", "a folder of its own for the copy (photos.db, library/)")
	users := fs.String("users", "", "only these people (emails, comma-separated)")
	from := fs.String("originals-from", "", "read originals from this machine's disk: IMMICH_PREFIX=LOCAL_DIR (e.g. /data=/immich)")
	workers := fs.Int("workers", 4, "originals copied at once")
	verify := fs.Bool("verify", true, "read every copied original back and check its SHA-1")
	reportFile := fs.String("report", "", "write the report (JSON) here as well")
	_ = fs.Parse(args)
	if *to != "native" {
		moveFail("only -to native is built so far")
	}
	if !*dry {
		moveFail("only dry runs (-dry-run) for now: switching an install comes with the library mover")
	}
	server.Version = version
	cfg, log, st := mustLoad()
	defer st.Close()
	srv := server.New(cfg, st, log, nil)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := srv.PrepareForMove(ctx); err != nil {
		moveFail(err.Error())
	}
	o := server.DryRunOptions{TargetDir: *target, Options: mover.Options{Workers: *workers, Verify: *verify, Log: log}}
	if *users != "" {
		o.Users = strings.Split(*users, ",")
	}
	if *from != "" {
		prefix, dir, ok := strings.Cut(*from, "=")
		if !ok {
			moveFail("-originals-from is IMMICH_PREFIX=LOCAL_DIR")
		}
		o.LocalPath = func(p string) string { return immich.OriginalPath(p, prefix, dir) }
	}
	last := time.Now()
	o.Progress = func(done, total int) {
		if done == total || time.Since(last) > 30*time.Second {
			last = time.Now()
			log.Info("move: originals", "done", done, "of", total)
		}
	}
	reports, err := srv.DryRunMove(ctx, o)
	b, _ := json.MarshalIndent(reports, "", "  ")
	if *reportFile != "" {
		if werr := os.WriteFile(*reportFile, b, 0o640); werr != nil {
			log.Error("write the report", "err", werr)
		}
	}
	fmt.Println(string(b))
	if err != nil {
		moveFail(err.Error())
	}
}

func moveFail(msg string) {
	fmt.Fprintln(os.Stderr, "pocket-photos move:", msg)
	os.Exit(1)
}
