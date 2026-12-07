package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/config"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/immichcontract"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/immich"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/librarytest"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/native"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mover"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
)

// TestLiveImmichMove rehearses switching an install between Immich (bundled) and
// the Pocket library, both ways, with two people, against the live Immich of
// scripts/immich-live/run.sh (move): a shared album, a stack, favourites,
// archive, trash, a Live Photo, a description, a viewer edit, a named person
// and a shared link; a phone upload right before the switch, the phone inbox
// and a change right after it, photos that reach the old library after the
// switch, and the way back (a round trip: old links keep working).
//
// The Pocket library makes pictures with libvips and ffmpeg: run it where those
// are (run.sh move runs it in the same container as make test-native).
func TestLiveImmichMove(t *testing.T) {
	base := os.Getenv("IMMICH_LIVE_URL")
	if base == "" || os.Getenv("IMMICH_LIVE_MOVE") != "1" {
		t.Skip("IMMICH_LIVE_URL / IMMICH_LIVE_MOVE not set (scripts/immich-live/run.sh move)")
	}
	raw, err := os.ReadFile(os.Getenv("IMMICH_CONTRACT_STATE"))
	if err != nil {
		t.Fatal(err)
	}
	var cst immichcontract.State
	if err := json.Unmarshal(raw, &cst); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()

	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	db, err := store.Open(filepath.Join(dir, "move.db"), log)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := &config.Config{DataDir: dir, ImmichURL: base, ImmichPublicURL: base, ImmichBundled: "true", LibraryDriver: library.DriverImmichBundled,
		LibraryDriverSet: true, LibraryDir: filepath.Join(dir, "library"), AuthMode: "local", SessionTTL: time.Hour, BaseURL: "https://photos.example",
		InboxEnabled: true, Timezone: "UTC", TrashFor: 30 * 24 * time.Hour, MoveKeepDays: 30, WatchAfter: "move", WatchEvery: time.Hour}
	s := New(cfg, db, log, nil)
	if err := s.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	// the administrator the contract made is Pocket's: after bundledLoop's own first try (it gives up on an
	// Immich someone else set up), so the two don't race over the sealed password
	for i := 0; i < 60; i++ {
		if _, state := s.bundledReady(); !strings.Contains(state, "is starting") {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	for try := 0; ; try++ {
		if err := s.sealKV(ctx, kvBundledAdmin, cst.Vars["adminPassword"]); err != nil {
			t.Fatal(err)
		}
		err := s.setupBundled(ctx)
		if err == nil {
			break
		}
		if try == 10 {
			t.Fatalf("bundled setup: %v", err)
		}
		time.Sleep(time.Second)
	}
	s.setBundled(true, "")

	stamp := time.Now().Format("150405")
	person := func(email, role string) (*store.User, *http.Cookie, string) {
		u := &store.User{Email: email, Name: strings.Split(email, "@")[0], Role: role}
		if err := db.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
		tok, err := db.CreateSession(ctx, u.ID, 2*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		app, _, err := db.CreateAPIToken(ctx, u.ID, "Phone backup")
		if err != nil {
			t.Fatal(err)
		}
		return u, &http.Cookie{Name: sessionCookie, Value: tok}, app
	}
	ua, cka, appA := person("ana-"+stamp+"@move.invalid", "admin")
	ub, ckb, _ := person("ben-"+stamp+"@move.invalid", "member")
	open := func(u *store.User) *immich.Lib {
		c, err := s.connection(ctx, u)
		if err != nil {
			t.Fatalf("connection for %s: %v", u.Email, err)
		}
		return s.immichLib(c)
	}
	la, lb := open(ua), open(ub)

	// ---- the library in Immich ----
	shot := func(n int, lat float64) []byte {
		return librarytest.Photo(librarytest.Shot{Taken: time.Date(2023, 4, n, 9, 0, 0, 0, time.UTC), Lat: lat, Lon: 17.8, Make: "Rehearsal"})
	}
	up := func(l *immich.Lib, name string, b []byte) string {
		t.Helper()
		u, err := l.Upload(ctx, library.Upload{Name: name, Body: bytes.NewReader(b)})
		if err != nil {
			t.Fatalf("upload %s: %v", name, err)
		}
		return u.ID
	}
	var a []string
	for n := 1; n <= 6; n++ {
		a = append(a, up(la, fmt.Sprintf("A_%d.JPG", n), shot(n, 43.34)))
	}
	media := immichcontract.Media()
	clip, _ := fs.ReadFile(media, "clip.mp4")
	portrait, _ := fs.ReadFile(media, "portrait.jpg")
	livePic := up(la, "IMG_LIVE.HEIC.JPG", shot(20, 0))
	liveVid := up(la, "IMG_LIVE.MOV", clip)
	face := up(la, "PORTRAIT.JPG", portrait)
	b1, b2 := up(lb, "B_1.JPG", shot(7, 45.0)), up(lb, "B_2.JPG", shot(8, 0))
	if err := la.Settle(ctx, func(l string) { t.Log(l) }); err != nil {
		t.Fatal(err)
	}
	if err := la.LinkLive(ctx, livePic, liveVid); err != nil {
		t.Fatalf("live photo: %v", err)
	}
	yes := true
	must := func(err error, what string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	must(la.UpdateAssets(ctx, a[:1], library.Patch{Favorite: &yes}), "favourite")
	must(la.UpdateAssets(ctx, a[1:2], library.Patch{Archived: &yes}), "archive")
	desc := "the rehearsal's description"
	_, err = la.UpdateAsset(ctx, a[2], library.Patch{Description: &desc})
	must(err, "description")
	must(la.Trash(ctx, a[5:6], false), "trash")
	al, err := la.CreateAlbum(ctx, "Rehearsal", a[:4])
	must(err, "album")
	_, err = la.ShareAlbum(ctx, al.ID, library.MemberInput{Email: ub.Email, Role: "editor"})
	must(err, "share the album")
	st, err := la.Stack(ctx, []string{a[3], a[0]})
	must(err, "stack")
	must(la.SetEdits(ctx, a[4], []library.Edit{{Op: "rotate", Angle: 90}}), "viewer edit")
	_, err = lb.CreateAlbum(ctx, "Ben's", []string{b1})
	must(err, "B's album")
	link, err := la.CreateSharedLink(ctx, library.SharedLinkInput{AlbumID: al.ID, Label: "for grandma", AllowDownload: true})
	must(err, "shared link")
	// a named person, on a face box made by hand (the rehearsal's pictures have no real faces)
	var zora struct {
		ID string `json:"id"`
	}
	must(immichJSON(ctx, la, "POST", "/people", map[string]any{"name": "Zora"}, &zora), "person")
	must(immichJSON(ctx, la, "POST", "/faces", map[string]any{"personId": zora.ID, "assetId": face, "imageWidth": 1000, "imageHeight": 1000,
		"x": 300, "y": 200, "width": 250, "height": 300}, nil), "face")
	if err := la.Settle(ctx, func(l string) { t.Log(l) }); err != nil {
		t.Fatal(err)
	}

	// ---- helpers for the move routes ----
	type view struct {
		Move *struct {
			ID       int64  `json:"id"`
			From     string `json:"from"`
			To       string `json:"to"`
			State    string `json:"state"`
			Step     string `json:"step"`
			Error    string `json:"error"`
			Running  bool   `json:"running"`
			Digest   string `json:"digest"`
			Matches  bool   `json:"matches"`
			Accepted bool   `json:"accepted"`
			CanBack  bool   `json:"can_move_back"`
		} `json:"move"`
	}
	status := func() view {
		w := request(s, "GET", "/api/v1/library/move", nil, cka)
		if w.Code != 200 {
			t.Fatalf("move status: %d %s", w.Code, w.Body)
		}
		var v view
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		return v
	}
	waitIdle := func(what string) view {
		t.Helper()
		last := ""
		for deadline := time.Now().Add(25 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
			v := status()
			if line := v.Move.State + ": " + v.Move.Step; line != last {
				t.Logf("%s: %s", what, line)
				last = line
			}
			if !v.Move.Running && v.Move.State != "copying" && v.Move.State != "switching" {
				return v
			}
		}
		t.Fatalf("%s didn't finish", what)
		return view{}
	}
	reports := func(id int64) []mover.Report {
		w := request(s, "GET", fmt.Sprintf("/api/v1/library/move/%d/report", id), nil, cka)
		var v struct {
			Reports []mover.Report `json:"reports"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		for _, r := range v.Reports {
			js, _ := json.MarshalIndent(r, "", "  ")
			t.Logf("report %s → %s:\n%s", r.From, r.To, js)
		}
		return v.Reports
	}
	move := func(to string, beforeSwitch func(id int64)) []mover.Report {
		t.Helper()
		if w := request(s, "POST", "/api/v1/library/move/plan", map[string]any{"to": to}, cka); w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) {
			t.Fatalf("plan → %s: %d %s", to, w.Code, w.Body)
		}
		if w := request(s, "POST", "/api/v1/library/move", map[string]any{"to": to}, ckb); w.Code != 403 {
			t.Fatalf("a member started a move: %d", w.Code)
		}
		if w := request(s, "POST", "/api/v1/library/move", map[string]any{"to": to}, cka); w.Code != 202 {
			t.Fatalf("start → %s: %d %s", to, w.Code, w.Body)
		}
		v := waitIdle("copy → " + to)
		if v.Move.State != "copied" || !v.Move.Matches {
			reports(v.Move.ID)
			t.Fatalf("copy → %s: %+v", to, v.Move)
		}
		// a second run brings only what changed (nothing)
		if w := request(s, "POST", fmt.Sprintf("/api/v1/library/move/%d/run", v.Move.ID), nil, cka); w.Code != 202 {
			t.Fatalf("copy again: %d %s", w.Code, w.Body)
		}
		v = waitIdle("copy again → " + to)
		for _, r := range reports(v.Move.ID) {
			if r.Copied+r.Linked != 0 || !r.Matches {
				t.Fatalf("a second run copied again: %+v", r)
			}
		}
		if w := request(s, "POST", fmt.Sprintf("/api/v1/library/move/%d/switch", v.Move.ID), nil, cka); w.Code != 409 {
			t.Fatalf("switched without accepting the exceptions: %d", w.Code)
		}
		if w := request(s, "POST", fmt.Sprintf("/api/v1/library/move/%d/accept", v.Move.ID), map[string]any{"digest": v.Move.Digest}, cka); w.Code != 200 {
			t.Fatalf("accept: %d %s", w.Code, w.Body)
		}
		if beforeSwitch != nil {
			beforeSwitch(v.Move.ID)
		}
		if w := request(s, "POST", fmt.Sprintf("/api/v1/library/move/%d/switch", v.Move.ID), nil, cka); w.Code != 202 {
			t.Fatalf("switch: %d %s", w.Code, w.Body)
		}
		v = waitIdle("switch → " + to)
		out := reports(v.Move.ID)
		if v.Move.State != "switched" || s.driver() != to {
			t.Fatalf("switch → %s: %+v (driver %s)", to, v.Move, s.driver())
		}
		return out
	}
	opens := func(ck *http.Cookie, id string) int {
		return request(s, "GET", "/api/v1/photos/assets/"+id, nil, ck).Code
	}

	// ==== Immich → the Pocket library ====
	late := shot(21, 0)
	toNative := move(library.DriverNative, func(int64) {
		// a phone upload to Immich right before the switch: the last copy brings it, once
		up(la, "LAST_MINUTE.JPG", late)
	})
	exc := map[string]int{}
	for _, r := range toNative {
		if !r.Matches {
			t.Fatalf("%s: counts differ: %v", r.Person, r.Mismatched)
		}
		for _, e := range r.Exceptions {
			exc[e.Kind]++
		}
	}
	if exc["shared_link"] != 1 {
		t.Fatalf("the shared link should be listed (the Pocket library has none): %v", exc)
	}
	nl := s.native.For(native.User{ID: ua.ID, Email: ua.Email, Name: ua.Name})
	// old IDs open for their owner, not for the other person; the stored thumbnail URL works
	for _, id := range append(a[:5], livePic, face) {
		if c := opens(cka, id); c != 200 {
			t.Fatalf("photo %s after the switch: %d", id, c)
		}
	}
	if c := opens(ckb, a[4]); c != 404 {
		t.Fatalf("Ben opened Ana's private photo: %d", c)
	}
	if c := opens(ckb, a[0]); c != 200 {
		t.Fatalf("Ben can't open a photo of the album shared with him: %d", c)
	}
	if c := opens(ckb, b2); c != 200 {
		t.Fatalf("Ben's own photo: %d", c)
	}
	_ = s.native.RunPending(ctx)
	if w := request(s, "GET", "/api/v1/immich/assets/"+a[0]+"/thumbnail", nil, cka); w.Code != 200 {
		t.Fatalf("a stored thumbnail URL after the switch: %d", w.Code)
	}
	got, err := nl.Asset(ctx, a[0])
	must(err, "a moved photo")
	if !got.Favorite || got.StackID != st.ID {
		t.Fatalf("favourite/stack: %+v", got)
	}
	if got, _ := nl.Asset(ctx, a[2]); got == nil || got.Description != desc {
		t.Fatalf("description: %+v", got)
	}
	if got, _ := nl.Asset(ctx, livePic); got == nil || got.LiveVideoID != liveVid {
		t.Fatalf("live photo: %+v", got)
	}
	edited := mover.DerivedID(a[4], "edited")
	if got, err := nl.Asset(ctx, edited); err != nil || got.StackID == "" {
		t.Fatalf("the edited copy stacked on the viewer-edited photo: %+v %v", got, err)
	}
	if kept, _ := nl.KeptEdits(ctx, a[4]); len(kept) != 1 || kept[0].Angle != 90 {
		t.Fatalf("the edits kept in Pocket's format: %+v", kept)
	}
	if got, _ := nl.Asset(ctx, face); got == nil || len(got.People) != 1 || got.People[0].Name != "Zora" {
		t.Fatalf("the named person: %+v", got)
	}
	if page, err := nl.Search(ctx, library.Query{Text: "LAST_MINUTE", Match: "filename"}); err != nil || len(page.Items) != 1 {
		t.Fatalf("the upload right before the switch arrived %v times (%v)", page, err)
	}
	// the phone inbox delivers into the new library, and a change right after the switch
	newPic := shot(22, 0)
	w := dav(s, http.MethodPut, "/dav/Camera/AFTER.JPG", ua.Email, appA, bytes.NewReader(newPic), nil)
	if w.Code != 201 {
		t.Fatalf("inbox after the switch: %d %s", w.Code, w.Body)
	}
	inboxID := strings.Trim(w.Header().Get("ETag"), `"`)
	if got, err := nl.Asset(ctx, inboxID); err != nil || got.Name != "AFTER.JPG" {
		t.Fatalf("the inbox photo in the Pocket library: %+v %v", got, err)
	}
	if w := request(s, "PATCH", "/api/v1/photos/assets/"+a[1], map[string]any{"favorite": true}, cka); w.Code != 200 {
		t.Fatalf("a change after the switch: %d %s", w.Code, w.Body)
	}
	// a photo that still reaches the old Immich (its phone app) is found and brought over
	strayB := shot(23, 0)
	stray := up(la, "STRAY.JPG", strayB)
	w = request(s, "GET", "/api/v1/library/move/late", nil, cka)
	if !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatalf("late arrivals: %s", w.Body)
	}
	if w := request(s, "POST", "/api/v1/library/move/late", nil, cka); w.Code != 202 {
		t.Fatalf("bring them: %d %s", w.Code, w.Body)
	}
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(2 * time.Second) {
		if _, err := nl.Asset(ctx, stray); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the late photo wasn't brought over")
		}
	}
	for status().Move.Running {
		time.Sleep(time.Second)
	}

	// ==== and back: the Pocket library → Immich (a round trip) ====
	if v := status(); !v.Move.CanBack {
		t.Fatalf("no way back: %+v", v.Move)
	}
	toImmich := move(library.DriverImmichBundled, nil)
	for _, r := range toImmich {
		if !r.Matches {
			t.Fatalf("%s: counts differ on the way back: %v", r.Person, r.Mismatched)
		}
	}
	la = open(ua)
	for _, id := range append(append([]string{}, a[:5]...), livePic, face, edited, inboxID, stray) {
		if c := opens(cka, id); c != 200 {
			t.Fatalf("photo %s after the round trip: %d", id, c)
		}
		if w := request(s, "GET", "/api/v1/immich/assets/"+id+"/thumbnail", nil, cka); w.Code != 200 {
			t.Fatalf("stored thumbnail URL of %s after the round trip: %d", id, w.Code)
		}
	}
	if c := opens(ckb, a[4]); c != 404 {
		t.Fatalf("Ben opened Ana's private photo after the round trip: %d", c)
	}
	if got, err := la.Asset(ctx, a[1]); err != nil || !got.Favorite || !got.Archived {
		t.Fatalf("the change made after the first switch: %+v %v", got, err)
	}
	if got, err := la.Asset(ctx, a[0]); err != nil || got.StackID != st.ID {
		t.Fatalf("stack after the round trip: %+v %v", got, err)
	}
	if got, err := la.Album(ctx, al.ID); err != nil || got.Count != 4 || len(got.Members) < 2 {
		t.Fatalf("the shared album after the round trip: %+v %v", got, err)
	}
	if got, err := la.Asset(ctx, face); err != nil || len(got.People) == 0 || got.People[0].Name != "Zora" {
		t.Fatalf("the named person after the round trip: %+v %v", got, err)
	}
	if edits, err := la.Edits(ctx, a[4]); err != nil || len(edits) != 1 {
		t.Fatalf("viewer edits after the round trip: %+v %v", edits, err)
	}
	if links, err := la.SharedLinks(ctx); err != nil || len(links) == 0 || links[0].ID != link.ID {
		t.Fatalf("the shared link stayed in Immich: %+v %v", links, err)
	}
	if page, err := la.Search(ctx, library.Query{Text: "LAST_MINUTE", Match: "filename"}); err != nil || len(page.Items) != 1 {
		t.Fatalf("the last-minute upload after the round trip: %+v %v", page, err)
	}
}

// immichJSON calls Immich as the person (the rehearsal's own setup).
func immichJSON(ctx context.Context, l *immich.Lib, method, path string, in, out any) error {
	b, _ := json.Marshal(in)
	res, err := l.Do(ctx, method, path, bytes.NewReader(b), http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}})
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		var e map[string]any
		_ = json.NewDecoder(res.Body).Decode(&e)
		return fmt.Errorf("%s %s: %d %v", method, path, res.StatusCode, e)
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}
