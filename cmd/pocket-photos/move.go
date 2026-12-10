package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/immich"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mover"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/server"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

const moveUsage = `pocket-photos move: move the library to another driver (docs/moving.md)

  move status                         the move under way, or the last one
  move plan  -to DRIVER [-immich-url URL] [-dir DIR]
                                      what a move takes: disk, time, what carries over, what blocks it
  move start -to DRIVER [-immich-url URL] [-dir DIR]
                                      start copying (the library stays in use); refuses when disk is short;
                                      -dir: the Pocket library's folder (one of plan's places, e.g. /disks/storage/pocket-library)
  move run                            copy again: only what changed since the last run
  move report                         every person's counts and exceptions
  move accept                         accept the exceptions as they are now
  move switch                         pause changes, copy the last changes, check, switch the install
  move cancel                         stop the move (the install keeps its library)
  move late [-bring]                  after a switch: photos that still reached the old library
  move back                           move back to the library the install came from (within the keep period)
  move -to native -dry-run -target DIR …   a dry run into a copy of its own (the install doesn't change)

DRIVER is native, immich-bundled or immich-external. The commands talk to the running
Pocket Photos on this machine (PORT) as its first administrator.
`

// runMove: pocket-photos move <command> …, or the dry run.
func runMove(args []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		for _, a := range args {
			if a == "-dry-run" || a == "--dry-run" || strings.HasPrefix(a, "-dry-run=") {
				runDryMove(args)
				return
			}
		}
		fmt.Fprint(os.Stderr, moveUsage)
		os.Exit(2)
	}
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet("move "+cmd, flag.ExitOnError)
	to := fs.String("to", "", "native, immich-bundled or immich-external")
	url := fs.String("immich-url", "", "the Immich address (immich-external)")
	dir := fs.String("dir", "", "to the Pocket library: its folder (one of the places plan lists)")
	bring := fs.Bool("bring", false, "bring the late photos over")
	wait := fs.Bool("wait", true, "wait for a copy or a switch to finish, showing what it does")
	_ = fs.Parse(rest)
	c := newMoveClient()
	defer c.close()
	body := map[string]any{"to": *to}
	if *url != "" {
		body["immich_url"] = *url
	}
	if *dir != "" {
		body["library_dir"] = *dir
	}
	switch cmd {
	case "status":
		c.print(c.call("GET", "/library/move", nil))
	case "plan":
		c.print(c.call("POST", "/library/move/plan", body))
	case "start":
		c.call("POST", "/library/move", body)
		c.follow(*wait)
	case "run":
		c.call("POST", c.movePath("/run"), nil)
		c.follow(*wait)
	case "report":
		c.print(c.call("GET", c.movePath("/report"), nil))
	case "accept":
		st := c.status()
		mv, _ := st["move"].(map[string]any)
		if mv == nil {
			c.fail("there is no move")
		}
		c.print(c.call("POST", c.movePath("/accept"), map[string]any{"digest": mv["digest"]}))
	case "switch":
		c.call("POST", c.movePath("/switch"), nil)
		c.follow(*wait)
	case "cancel":
		c.print(c.call("POST", c.movePath("/cancel"), nil))
	case "late":
		if *bring {
			c.print(c.call("POST", "/library/move/late", nil))
		} else {
			c.print(c.call("GET", "/library/move/late", nil))
		}
	case "back":
		st := c.status()
		sw, _ := st["last_switch"].(map[string]any)
		if sw == nil || sw["can_move_back"] != true {
			c.fail("there is no switch to go back from (or its keep period is over)")
		}
		c.call("POST", "/library/move", map[string]any{"to": sw["from"]})
		c.follow(*wait)
	default:
		c.close()
		fmt.Fprint(os.Stderr, moveUsage)
		os.Exit(2)
	}
}

type moveClient struct {
	base, token string
	st          *store.Store
	tokenID     int64
	uid         int64
}

// newMoveClient signs in to the running app as its first administrator with a
// token made for this command (removed when it ends).
func newMoveClient() *moveClient {
	cfg, _, st := mustLoad()
	ctx := context.Background()
	users, err := st.ListUsers(ctx)
	if err != nil {
		moveFail(err.Error())
	}
	var admin *store.User
	for i := range users {
		if users[i].Role == "admin" {
			admin = &users[i]
			break
		}
	}
	if admin == nil {
		moveFail("this install has no administrator")
	}
	tok, t, err := st.CreateAPIToken(ctx, admin.ID, "pocket-photos move (command line)")
	if err != nil {
		moveFail(err.Error())
	}
	return &moveClient{base: fmt.Sprintf("http://127.0.0.1:%d/api/v1", cfg.Port), token: tok, st: st, tokenID: t.ID, uid: admin.ID}
}

func (c *moveClient) close() {
	if c.st != nil {
		_ = c.st.DeleteAPIToken(context.Background(), c.uid, c.tokenID)
		c.st.Close()
		c.st = nil
	}
}

func (c *moveClient) fail(msg string) {
	c.close()
	moveFail(msg)
}

func (c *moveClient) call(method, path string, body any) map[string]any {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.fail("Pocket Photos isn't answering on this machine: " + err.Error())
	}
	defer res.Body.Close()
	var out map[string]any
	raw, _ := io.ReadAll(res.Body)
	_ = json.Unmarshal(raw, &out)
	if res.StatusCode >= 300 {
		if plan, ok := out["plan"].(map[string]any); ok {
			c.print(plan)
		}
		msg := strings.TrimSpace(string(raw))
		if out != nil && out["error"] != nil {
			msg = fmt.Sprint(out["error"])
		}
		c.fail(msg)
	}
	return out
}

func (c *moveClient) status() map[string]any { return c.call("GET", "/library/move", nil) }

func (c *moveClient) movePath(suffix string) string {
	st := c.status()
	mv, _ := st["move"].(map[string]any)
	if mv == nil {
		c.fail("there is no move")
	}
	return fmt.Sprintf("/library/move/%v%s", mv["id"], suffix)
}

func (c *moveClient) print(v map[string]any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}

// follow shows what the move does until it stops.
func (c *moveClient) follow(wait bool) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	last := ""
	for {
		st := c.status()
		mv, _ := st["move"].(map[string]any)
		if mv == nil {
			return
		}
		line := fmt.Sprintf("%v: %v", mv["state"], mv["step"])
		if line != last {
			fmt.Fprintf(os.Stderr, "[%s] %s\n", time.Now().Format("15:04:05"), line)
			last = line
		}
		if !wait || mv["running"] != true {
			c.print(mv)
			return
		}
		select {
		case <-ctx.Done():
			fmt.Fprintln(os.Stderr, "stopped watching (the move goes on in Pocket Photos)")
			return
		case <-time.After(3 * time.Second):
		}
	}
}

// runDryMove: pocket-photos move -to native -dry-run -target DIR …
func runDryMove(args []string) {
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
	if *to != "native" || !*dry {
		moveFail("a dry run is -to native -dry-run -target DIR (a real move: pocket-photos move start -to …)")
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
