package native

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

func TestPartnerSharing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	p1 := photo(t, e, e.a, "a1", "2024-06-10T10:00:00")
	pArch := photo(t, e, e.a, "a2", "2024-06-11T10:00:00")
	pLock := photo(t, e, e.a, "a3", "2024-06-12T10:00:00")
	pB := photo(t, e, e.b, "b1", "2024-06-13T10:00:00")

	yes := true
	if _, err := e.a.UpdateAsset(ctx, pArch, library.Patch{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	if err := e.a.SetVaultPIN(ctx, "", "1234"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.LockAssets(ctx, []string{pLock}); err != nil {
		t.Fatal(err)
	}

	// Before partner sharing, B cannot see A's photo.
	if _, err := e.b.Asset(ctx, p1); err == nil {
		t.Fatal("B should not see A's photo before partner sharing")
	}

	// A shares library with B.
	if _, err := e.a.AddPartner(ctx, e.b.u.Email); err != nil {
		t.Fatal(err)
	}
	pa, err := e.a.Partners(ctx)
	if err != nil || len(pa.SharingWith) != 1 || pa.SharingWith[0].Email != e.b.u.Email {
		t.Fatalf("A partners: %+v, err=%v", pa, err)
	}
	pb, err := e.b.Partners(ctx)
	if err != nil || len(pb.SharedBy) != 1 || pb.SharedBy[0].Email != e.a.u.Email {
		t.Fatalf("B partners: %+v, err=%v", pb, err)
	}

	// B can open A's normal photo, but NOT archived or locked ones.
	if _, err := e.b.Asset(ctx, p1); err != nil {
		t.Fatalf("B should see A's normal photo: %v", err)
	}
	if _, err := e.b.Asset(ctx, pArch); err == nil {
		t.Fatal("B should NOT see A's archived photo")
	}
	if _, err := e.b.Asset(ctx, pLock); err == nil {
		t.Fatal("B should NOT see A's locked photo")
	}

	// B browsing A's partner library directly sees only p1.
	page, err := e.b.Search(ctx, library.Query{PartnerEmail: e.a.u.Email})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != p1 {
		t.Fatalf("partner search got %+v, err=%v", page, err)
	}

	// B's main timeline still has only pB until show_in_timeline is enabled.
	page, err = e.b.Search(ctx, library.Query{})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != pB {
		t.Fatalf("B main timeline before toggle: %+v, err=%v", page, err)
	}

	// Toggle show_in_timeline ON: viewCache & Timeline & Search all include p1.
	if err := e.b.SetPartnerTimeline(ctx, e.a.u.Email, true); err != nil {
		t.Fatal(err)
	}
	buckets, err := e.b.Timeline(ctx, library.Query{})
	if err != nil || len(buckets) != 1 || buckets[0].Count != 2 {
		t.Fatalf("B timeline buckets with partner: %+v, err=%v", buckets, err)
	}
	page, err = e.b.Search(ctx, library.Query{})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("B search with partner: got %d items, err=%v", len(page.Items), err)
	}

	// B cannot modify A's photo.
	if _, err := e.b.UpdateAsset(ctx, p1, library.Patch{Favorite: &yes}); err == nil {
		t.Fatal("B should not be able to modify A's photo")
	}

	// Remove partner: B immediately loses access and timeline count drops back to 1.
	if err := e.a.RemovePartner(ctx, e.b.u.Email, "out"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.Asset(ctx, p1); err == nil {
		t.Fatal("B should lose access after RemovePartner")
	}
	buckets, err = e.b.Timeline(ctx, library.Query{})
	if err != nil || len(buckets) != 1 || buckets[0].Count != 1 {
		t.Fatalf("B timeline after unshare: %+v, err=%v", buckets, err)
	}
}

func TestLockedFolder(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	p1 := photo(t, e, e.a, "secret", "2024-05-10T10:00:00")
	p2 := photo(t, e, e.a, "public", "2024-05-11T10:00:00")
	al, err := e.a.CreateAlbum(ctx, "Mix", []string{p1, p2})
	if err != nil {
		t.Fatal(err)
	}

	// Cannot lock before setting a PIN.
	if _, err := e.a.LockAssets(ctx, []string{p1}); err == nil {
		t.Fatal("expected LockAssets to fail without PIN")
	}

	// Set PIN and verify.
	if err := e.a.SetVaultPIN(ctx, "", "9876"); err != nil {
		t.Fatal(err)
	}
	ok, err := e.a.VerifyVaultPIN(ctx, "9876")
	if err != nil || !ok {
		t.Fatalf("VerifyVaultPIN valid failed: ok=%v err=%v", ok, err)
	}
	if ok, _ := e.a.VerifyVaultPIN(ctx, "0000"); ok {
		t.Fatal("wrong PIN accepted")
	}

	// Lock p1: disappears from timeline, album, stats, and direct Asset() without unlocked ctx.
	n, err := e.a.LockAssets(ctx, []string{p1})
	if err != nil || n != 1 {
		t.Fatalf("LockAssets: n=%d err=%v", n, err)
	}
	if _, err := e.a.Asset(ctx, p1); err == nil {
		t.Fatal("locked asset visible without unlocked vault context")
	}
	page, err := e.a.Search(ctx, library.Query{})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != p2 {
		t.Fatalf("main search leaked locked photo: %+v", page)
	}
	alPage, err := e.a.Search(ctx, library.Query{AlbumID: al.ID})
	if err != nil || len(alPage.Items) != 1 || alPage.Items[0].ID != p2 {
		t.Fatalf("album still contained locked photo: %+v", alPage)
	}
	lockedClosed, err := e.a.Search(ctx, library.Query{Locked: true})
	if err != nil || len(lockedClosed.Items) != 0 {
		t.Fatalf("locked query returned items without unlocked ctx: %+v", lockedClosed)
	}

	// With unlocked vault context, owner sees p1 and can unlock it.
	uctx := WithVaultUnlocked(ctx)
	lockedOpen, err := e.a.Search(uctx, library.Query{Locked: true})
	if err != nil || len(lockedOpen.Items) != 1 || lockedOpen.Items[0].ID != p1 || !lockedOpen.Items[0].Locked {
		t.Fatalf("locked query with unlocked ctx: %+v, err=%v", lockedOpen, err)
	}
	if _, err := e.a.Asset(uctx, p1); err != nil {
		t.Fatalf("Asset with unlocked ctx failed: %v", err)
	}
	if _, err := e.a.UnlockAssets(ctx, []string{p1}); err == nil {
		t.Fatal("UnlockAssets should require unlocked ctx")
	}
	if n, err := e.a.UnlockAssets(uctx, []string{p1}); err != nil || n != 1 {
		t.Fatalf("UnlockAssets failed: n=%d err=%v", n, err)
	}
	if _, err := e.a.Asset(ctx, p1); err != nil {
		t.Fatalf("p1 should be back in library: %v", err)
	}
}

func TestGuestUploadLink(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.svc.linkKey = bytes.Repeat([]byte{7}, 32)
	e.svc.shareURL = "https://share.example"

	p1 := photo(t, e, e.a, "first", "2024-07-01T10:00:00")
	al, err := e.a.CreateAlbum(ctx, "Wedding", []string{p1})
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)

	// Photo-only links cannot enable allow_upload.
	if _, err := e.a.CreateSharedLink(ctx, library.SharedLinkInput{IDs: []string{p1}, ExpiresAt: exp, AllowUpload: true}); err == nil {
		t.Fatal("photo-only link should reject allow_upload")
	}

	link, err := e.a.CreateSharedLink(ctx, library.SharedLinkInput{AlbumID: al.ID, ExpiresAt: exp, AllowUpload: true})
	if err != nil || !link.AllowUpload {
		t.Fatalf("CreateSharedLink allow_upload: %+v err=%v", link, err)
	}
	tok := link.URL[len("https://share.example/s/"):]
	sh, err := e.svc.OpenShare(ctx, tok)
	if err != nil || !sh.AllowUpload {
		t.Fatalf("OpenShare: %+v err=%v", sh, err)
	}

	// Upload a fresh JPEG through the guest link.
	im := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for y := range 30 {
		for x := range 40 {
			im.SetRGBA(x, y, color.RGBA{200, 100, 50, 255})
		}
	}
	var jbuf bytes.Buffer
	if err := jpeg.Encode(&jbuf, im, nil); err != nil {
		t.Fatal(err)
	}
	up, err := e.svc.ShareUpload(ctx, sh, "guest.jpg", bytes.NewReader(jbuf.Bytes()))
	if err != nil || up.ID == "" {
		t.Fatalf("ShareUpload: %+v err=%v", up, err)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	list, total, err := e.svc.ShareAssets(ctx, sh, 0, 20)
	if err != nil || total != 2 || len(list) != 2 {
		t.Fatalf("ShareAssets after guest upload: total=%d len=%d err=%v", total, len(list), err)
	}
}

func TestAdjustEditsPlanAndRender(t *testing.T) {
	w, h, plan, err := planEdits(100, 80, []library.Edit{
		{Op: "adjust", Brightness: 0, Contrast: 0, Saturation: 0},
		{Op: "adjust", Brightness: 20, Contrast: 15, Saturation: -30},
	})
	if err != nil || w != 100 || h != 80 || len(plan) != 1 {
		t.Fatalf("planEdits adjust: %dx%d plan=%+v err=%v", w, h, plan, err)
	}
	if _, _, _, err := planEdits(100, 80, []library.Edit{{Op: "adjust", Brightness: 150}}); err == nil {
		t.Fatal("out-of-range brightness should fail")
	}

	e := newEnv(t)
	if e.svc.canEdit() != nil {
		t.Skip("libvips not installed on host; tested in container")
	}
	ctx := context.Background()
	// Use an RGBA PNG to also test alpha flattening in applyAdjust.
	img := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	for y := range 48 {
		for x := range 64 {
			img.SetNRGBA(x, y, color.NRGBA{R: 180, G: 90, B: 60, A: 200})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	up, err := e.a.Upload(ctx, library.Upload{Name: "alpha.png", Body: bytes.NewReader(buf.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.a.SetEdits(ctx, up.ID, []library.Edit{{Op: "adjust", Brightness: 15, Contrast: 10, Saturation: 25}}); err != nil {
		t.Fatalf("SetEdits adjust on RGBA PNG: %v", err)
	}
	if err := e.a.ClearEdits(ctx, up.ID); err != nil {
		t.Fatal(err)
	}
}
