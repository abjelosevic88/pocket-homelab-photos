package native

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// TestEditsOnRealFiles edits every file in PPHOTOS_EDIT_FILES (private photos, not in the repository):
// crop a centred half, turn it a quarter, and checks the edited picture's size against the plan.
func TestEditsOnRealFiles(t *testing.T) {
	dir := os.Getenv("PPHOTOS_EDIT_FILES")
	if dir == "" {
		t.Skip("PPHOTOS_EDIT_FILES is not set")
	}
	e := linkEnv(t)
	ctx := context.Background()
	ents, _ := os.ReadDir(dir)
	for _, ent := range ents {
		if filepath.Ext(ent.Name()) == ".txt" {
			continue
		}
		b, _ := os.ReadFile(filepath.Join(dir, ent.Name()))
		up, err := e.a.Upload(ctx, library.Upload{Name: ent.Name(), Body: bytes.NewReader(b)})
		if err != nil {
			t.Fatalf("%s: %v", ent.Name(), err)
		}
		if err := e.svc.RunPending(ctx); err != nil {
			t.Fatal(err)
		}
		a, _ := e.a.Asset(ctx, up.ID)
		w, h := a.Width, a.Height
		edits := []library.Edit{{Op: "crop", X: w / 4, Y: h / 4, Width: w / 2, Height: h / 2}, {Op: "rotate", Angle: 90}}
		if err := e.a.SetEdits(ctx, up.ID, edits); err != nil {
			t.Fatalf("%s: %v", ent.Name(), err)
		}
		got, _ := e.a.Asset(ctx, up.ID)
		m, err := e.a.Media(ctx, up.ID, library.MediaFullsize, library.MediaOptions{Edited: true})
		if err != nil {
			t.Fatal(err)
		}
		pw, ph, _ := e.svc.vipsSize(ctx, fileOf(m))
		m.Body.Close()
		pm, _ := e.a.Media(ctx, up.ID, library.MediaPreview, library.MediaOptions{Edited: true})
		qw, qh, _ := e.svc.vipsSize(ctx, fileOf(pm))
		pm.Body.Close()
		t.Logf("%s: %dx%d (orientation %d) -> asset %dx%d, full %dx%d, preview %dx%d", ent.Name(), w, h, 0, got.Width, got.Height, pw, ph, qw, qh)
		if got.Width != h/2 || got.Height != w/2 || abs(pw-h/2) > 2 || abs(ph-w/2) > 2 {
			t.Errorf("%s: edited size wrong", ent.Name())
		}
		out := filepath.Join(os.Getenv("PPHOTOS_EDIT_OUT"), ent.Name()+"-edited-preview.jpg")
		if os.Getenv("PPHOTOS_EDIT_OUT") != "" {
			c, _ := os.ReadFile(fileOf(pm))
			_ = os.WriteFile(out, c, 0o644)
			o, _ := e.a.Media(ctx, up.ID, library.MediaPreview, library.MediaOptions{Edited: false})
			c, _ = os.ReadFile(fileOf(o))
			o.Body.Close()
			_ = os.WriteFile(filepath.Join(os.Getenv("PPHOTOS_EDIT_OUT"), ent.Name()+"-preview.jpg"), c, 0o644)
		}
	}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
