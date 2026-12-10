package native

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

func writeExtJPEG(t *testing.T, p string, r, g, b uint8) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	im := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for y := range 24 {
		for x := range 32 {
			im.SetRGBA(x, y, color.RGBA{r, g, b, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, im, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestExternalLibraryReadInPlace(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// Reject system paths and paths overlapping LIBRARY_DIR.
	if _, err := e.svc.AddExternalLib(ctx, e.a.u.ID, "bad", "/etc", ""); err == nil {
		t.Fatal("expected /etc to be rejected")
	}
	if _, err := e.svc.AddExternalLib(ctx, e.a.u.ID, "bad", e.svc.Dir(), ""); err == nil {
		t.Fatal("expected LIBRARY_DIR to be rejected")
	}

	extDir := t.TempDir()
	f1 := filepath.Join(extDir, "2024", "one.jpg")
	f2 := filepath.Join(extDir, "2024", "two.jpg")
	writeExtJPEG(t, f1, 200, 50, 50)
	writeExtJPEG(t, f2, 50, 200, 50)
	_ = os.WriteFile(filepath.Join(extDir, "notes.txt"), []byte("ignore me"), 0o644)

	lib, err := e.svc.AddExternalLib(ctx, e.a.u.ID, "NAS", extDir, "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.ScanExternal(ctx, lib.ID)
	if err != nil || res.Added != 2 || res.Total != 2 {
		t.Fatalf("first scan: %+v err=%v", res, err)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}

	// Originals must NOT have been copied into LIBRARY_DIR/originals/.
	origEntries, _ := os.ReadDir(filepath.Join(e.svc.Dir(), "originals"))
	if len(origEntries) != 0 {
		t.Fatalf("expected zero copied originals, found %d entries", len(origEntries))
	}

	// Photos appear in search, can serve thumbnails & originals in place, and are excluded from backup Manifest.
	page, err := e.a.Search(ctx, library.Query{})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("search external assets: %d err=%v", len(page.Items), err)
	}
	m, err := e.a.Media(ctx, page.Items[0].ID, library.MediaOriginal, library.MediaOptions{})
	if err != nil {
		t.Fatalf("serve external original: %v", err)
	}
	m.Body.Close()

	manifest, err := Manifest(ctx, e.st.DB)
	if err != nil || len(manifest) != 0 {
		t.Fatalf("external originals should be excluded from managed backup manifest, got %d", len(manifest))
	}

	// Second scan with no changes skips both files in O(1).
	res2, err := e.svc.ScanExternal(ctx, lib.ID)
	if err != nil || res2.Added != 0 || res2.Skipped != 2 || res2.Removed != 0 {
		t.Fatalf("second scan: %+v err=%v", res2, err)
	}

	// Deleting one file on disk and rescanning removes it from the catalog.
	if err := os.Remove(f2); err != nil {
		t.Fatal(err)
	}
	res3, err := e.svc.ScanExternal(ctx, lib.ID)
	if err != nil || res3.Removed != 1 || res3.Total != 1 {
		t.Fatalf("third scan after disk delete: %+v err=%v", res3, err)
	}

	// Trashing+purging or removing the external library NEVER deletes the original file on disk!
	if err := e.svc.RemoveExternalLib(ctx, lib.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f1); err != nil {
		t.Fatalf("RemoveExternalLib deleted external original %s: %v", f1, err)
	}
	page, err = e.a.Search(ctx, library.Query{})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("catalog should be empty after RemoveExternalLib, got %d", len(page.Items))
	}
}
