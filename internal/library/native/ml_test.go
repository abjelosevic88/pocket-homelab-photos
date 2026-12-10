package native

import (
	"bytes"
	"context"
	"crypto/sha1"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mlclient"
)

// fakeML is the add-on, answering from tables keyed by the preview's bytes
// (each test photo's preview is its own name).
type fakeML struct {
	mu     sync.Mutex
	down   bool
	images map[string][]float32 // preview → picture vector
	texts  map[string][]float32 // words → vector
	faces  map[string][]fakeFace
	ocr    map[string]string
	calls  map[string]int
	// the other languages' model is still loading
	loadingLang bool
}

type fakeFace struct {
	box mlclient.Box
	vec []float32
}

func newFakeML() *fakeML {
	return &fakeML{images: map[string][]float32{}, texts: map[string][]float32{}, faces: map[string][]fakeFace{}, ocr: map[string]string{}, calls: map[string]int{}}
}

func (f *fakeML) setDown(v bool) { f.mu.Lock(); f.down = v; f.mu.Unlock() }

func (f *fakeML) gate(what string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[what]++
	if f.down {
		return fmt.Errorf("%w: connection refused", mlclient.ErrUnavailable)
	}
	return nil
}

func (f *fakeML) Health(context.Context) (*mlclient.Health, error) {
	if err := f.gate("health"); err != nil {
		return nil, err
	}
	return &mlclient.Health{Version: "test", Features: map[string]mlclient.FeatureState{
		"embed": {State: "ready", Model: "clip-test"}, "faces": {State: "ready", Model: "faces-test"}, "ocr": {State: "ready", Model: "ocr-test"}}}, nil
}

func (f *fakeML) EmbedImage(_ context.Context, img []byte) ([]float32, string, error) {
	if err := f.gate("embed"); err != nil {
		return nil, "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.images[string(img)]
	if !ok {
		v = []float32{0, 0, 0, 1}
	}
	return v, "clip-test", nil
}

func (f *fakeML) EmbedText(_ context.Context, text, lang string) ([]float32, string, error) {
	if err := f.gate("text"); err != nil {
		return nil, "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if lang == mlclient.AnyLanguage {
		if f.loadingLang {
			return nil, "", fmt.Errorf("%w: multilingual is loading its model", mlclient.ErrLoading)
		}
		if v, ok := f.texts[lang+":"+text]; ok {
			return v, "clip-test", nil
		}
	}
	return f.texts[text], "clip-test", nil
}

func (f *fakeML) Faces(_ context.Context, img []byte, boxes []mlclient.Box, _ ...string) (*mlclient.FacesResult, error) {
	if err := f.gate("faces"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r := &mlclient.FacesResult{Model: "faces-test"}
	known := f.faces[string(img)]
	for _, b := range boxes {
		var g mlclient.Face
		g.Box = b
		for _, k := range known {
			if boxIoU(k.box, b) > 0.5 {
				g.Embedding, g.Aligned = k.vec, true
			}
		}
		r.Given = append(r.Given, g)
	}
	for _, k := range known {
		r.Found = append(r.Found, mlclient.Face{Box: k.box, Score: 0.9, Embedding: k.vec})
	}
	return r, nil
}

func (f *fakeML) OCR(_ context.Context, img []byte) (*mlclient.OCRResult, error) {
	if err := f.gate("ocr"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return &mlclient.OCRResult{Model: "ocr-test", Text: f.ocr[string(img)]}, nil
}

// photo puts a photo in a person's library with its pictures made (the
// preview holds its name, which the fake add-on reads).
func photo(t *testing.T, e *env, l *Lib, name string, sortAt string) string {
	t.Helper()
	id := NewID()
	_, err := e.st.DB.Exec(`INSERT INTO native_assets(id, owner_id, checksum, path, name, mime, kind, size, sort_at, taken_local, added_at, status, thumb_at, width, height)
		VALUES(?,?,?,?,?,'image/jpeg','image',1,?,?,?,'ready','2026-12-07T00:00:00Z',1440,1080)`,
		id, l.u.ID, fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprint(l.u.ID, name)))), "originals/"+id+".jpg", name+".jpg", sortAt, sortAt, sortAt)
	if err != nil {
		t.Fatal(err)
	}
	p := e.svc.abs(thumbPath(l.u.ID, id, "preview"))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(name), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.svc.abs("originals/"+id+".jpg"), []byte(name), 0o640); err != nil {
		t.Fatal(err)
	}
	return id
}

// vec is a unit vector pointing mostly along axis i (of 8), turned a little by j.
func vec(i, j int, turn float64) []float32 {
	v := make([]float32, 8)
	v[i] = float32(math.Cos(turn))
	v[j] += float32(math.Sin(turn))
	return unitVec(v)
}

func withML(e *env, f *fakeML, sw MLSwitches) {
	e.svc.SetML(f, func() MLSwitches { return sw })
}

func TestSmartSearchRanksAndFallsBack(t *testing.T) {
	e := newEnv(t)
	f := newFakeML()
	withML(e, f, MLSwitches{SmartSearch: true})
	ctx := context.Background()
	dog := photo(t, e, e.a, "dog-in-the-park", "2024-01-01T10:00:00")
	both := photo(t, e, e.a, "dog-and-cat", "2024-01-02T10:00:00")
	cat := photo(t, e, e.a, "cat", "2024-01-03T10:00:00")
	other := photo(t, e, e.b, "b-dog", "2024-01-04T10:00:00") // someone else's: never in a's results
	f.images["dog-in-the-park"] = vec(0, 1, 0)
	f.images["dog-and-cat"] = vec(0, 1, 0.7)
	f.images["cat"] = vec(1, 0, 0)
	f.images["b-dog"] = vec(0, 1, 0)
	f.texts["a dog"] = vec(0, 1, 0.012) // the cat scores 0.012: just below the cut-off
	for _, p := range neutralPrompts {
		f.texts[p] = vec(7, 6, 0.1) // words that say nothing: nothing in the library looks like them
	}
	if n := e.svc.CatchUpML(ctx, false); n != 4 {
		t.Fatalf("catch-up queued %d, want 4", n)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	if got := countIn(t, e, `native_embeddings`); got != 4 {
		t.Fatalf("%d vectors, want 4", got)
	}
	feat, _ := e.a.Features(ctx)
	if feat.Features[core.PhotoFeatureSmartSearch].Status != core.PhotoFeatureOK {
		t.Fatalf("smart search: %+v", feat.Features[core.PhotoFeatureSmartSearch])
	}
	if feat.Features[core.PhotoFeatureFaces].Status != core.PhotoFeatureNeedsAddon {
		t.Fatalf("faces switched off should need switching on: %+v", feat.Features[core.PhotoFeatureFaces])
	}
	page, err := e.a.Search(ctx, library.Query{Text: "a dog", Match: "smart", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != dog || page.Next == "" {
		t.Fatalf("first page %v next %q", ids(page), page.Next)
	}
	page, err = e.a.Search(ctx, library.Query{Text: "a dog", Match: "smart", Limit: 1, Cursor: page.Next})
	if err != nil {
		t.Fatal(err)
	}
	// the cat doesn't show a dog: below the cut-off, not on any page
	if len(page.Items) != 1 || page.Items[0].ID != both || page.Next != "" {
		t.Fatalf("second page %v next %q", ids(page), page.Next)
	}
	// the metadata search's finds come after the pictures: "cat" is a file name
	f.texts["cat"] = vec(5, 6, 0) // shows nothing in the library
	page, _ = e.a.Search(ctx, library.Query{Text: "cat", Match: "smart"})
	if len(page.Items) != 2 || !contains([]string{cat, both}, page.Items[0].ID) {
		t.Fatalf("smart search for a file name: %v", ids(page))
	}
	_ = other

	// the add-on goes away: the feature says so, search falls back to the
	// metadata search (file names), browsing works, work waits without failing
	f.setDown(true)
	e.svc.markMLDown(fmt.Errorf("test"))
	feat, _ = e.a.Features(ctx)
	if st := feat.Features[core.PhotoFeatureSmartSearch]; st.Status != core.PhotoFeatureUnavailable {
		t.Fatalf("down: %+v", st)
	}
	page, err = e.a.Search(ctx, library.Query{Text: "park", Match: "smart"})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != dog {
		t.Fatalf("fallback: %v %v", page, err)
	}
	if page, err = e.a.Search(ctx, library.Query{}); err != nil || len(page.Items) != 3 {
		t.Fatalf("browsing while down: %v %v", page, err)
	}
	newer := photo(t, e, e.a, "new-dog", "2024-02-01T10:00:00")
	_ = e.svc.enqueue(ctx, jobEmbed, newer)
	if _, err := e.svc.runOne(ctx, jobEmbed); err != nil {
		t.Fatal(err)
	}
	var state string
	var attempts int
	_ = e.st.DB.QueryRow(`SELECT state, attempts FROM native_jobs WHERE kind='embed' AND asset_id=?`, newer).Scan(&state, &attempts)
	if state != "queued" || attempts != 0 {
		t.Fatalf("a job while the add-on is away: %s after %d tries, want queued, 0", state, attempts)
	}
	f.setDown(false)
	e.svc.markMLDown(nil) // asked again at once
	f.images["new-dog"] = vec(0, 1, 0)
	if _, err := e.svc.MLHealth(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	page, _ = e.a.Search(ctx, library.Query{Text: "a dog", Match: "smart", Limit: 1})
	if len(page.Items) != 1 || page.Items[0].ID != newer && page.Items[0].ID != dog {
		t.Fatalf("after the add-on came back: %v", ids(page))
	}
}

// countIn counts the rows of a table (with a WHERE).
func countIn(t *testing.T, e *env, from string, args ...any) int {
	t.Helper()
	var n int
	if err := e.st.DB.QueryRow(`SELECT COUNT(1) FROM `+from, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func ids(p *library.Page) []string {
	var out []string
	for _, a := range p.Items {
		out = append(out, a.Name)
	}
	return out
}

func TestMovedPeopleGetReferencesAndNewFacesLandOnThem(t *testing.T) {
	e := newEnv(t)
	f := newFakeML()
	withML(e, f, MLSwitches{Faces: true})
	ctx := context.Background()
	ana, ben := NewID(), NewID()
	for _, p := range []library.Person{{ID: ana, Name: "Ana"}, {ID: ben, Name: "Ben"}} {
		if err := e.a.ImportPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	box := mlclient.Box{0.4, 0.2, 0.6, 0.5}
	// the library moved in: two photos of Ana, one of Ben (boxes and names, no vectors)
	var moved []string
	for i, who := range []string{ana, ana, ben} {
		id := photo(t, e, e.a, fmt.Sprintf("moved-%d", i), fmt.Sprintf("2023-01-0%dT10:00:00", i+1))
		moved = append(moved, id)
		if err := e.a.ImportFaces(ctx, id, []library.ExportFace{{PersonID: who, X1: box[0], Y1: box[1], X2: box[2], Y2: box[3]}}); err != nil {
			t.Fatal(err)
		}
	}
	f.faces["moved-0"] = []fakeFace{{box, vec(0, 2, 0.1)}}
	f.faces["moved-1"] = []fakeFace{{box, vec(0, 2, 0.3)}}
	f.faces["moved-2"] = []fakeFace{{box, vec(1, 2, 0.2)}}
	// the test batch: new photos, faces nobody named
	newAna := photo(t, e, e.a, "new-ana", "2025-05-01T10:00:00")
	newBen := photo(t, e, e.a, "new-ben", "2025-05-02T10:00:00")
	stranger := photo(t, e, e.a, "stranger", "2025-05-03T10:00:00")
	f.faces["new-ana"] = []fakeFace{{mlclient.Box{0.1, 0.1, 0.3, 0.4}, vec(0, 2, 0.2)}}
	f.faces["new-ben"] = []fakeFace{{mlclient.Box{0.5, 0.1, 0.7, 0.4}, vec(1, 2, 0.25)}}
	f.faces["stranger"] = []fakeFace{{mlclient.Box{0.5, 0.1, 0.7, 0.4}, vec(5, 6, 0)}}

	// the new photos are read first: their faces wait for the references
	for _, id := range []string{newAna, newBen, stranger} {
		a, _ := e.svc.get(ctx, e.svc.w, id)
		img, _ := e.svc.preview(a)
		if err := e.svc.doFaces(ctx, f, a, img); err != nil {
			t.Fatal(err)
		}
	}
	if n := countIn(t, e, `native_faces WHERE pending=1`); n != 3 {
		t.Fatalf("%d faces wait, want 3", n)
	}
	// then the catch-up reads the rest: the moved faces first
	e.svc.CatchUpML(ctx, false)
	var first string
	_ = e.st.DB.QueryRow(`SELECT asset_id FROM native_jobs WHERE kind='faces' ORDER BY id LIMIT 1`).Scan(&first)
	if !contains(moved, first) {
		t.Fatalf("the first faces job is %s, want a photo with faces moved in", first)
	}
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countIn(t, e, `native_faces WHERE source='immich' AND embedding IS NOT NULL`); n != 3 {
		t.Fatalf("%d moved faces have vectors, want 3", n)
	}
	if n := countIn(t, e, `native_faces WHERE pending=1`); n != 0 {
		t.Fatalf("%d faces still wait", n)
	}
	on := func(asset string) string {
		var p string
		_ = e.st.DB.QueryRow(`SELECT COALESCE(person_id,'') FROM native_faces WHERE asset_id=? AND source='native'`, asset).Scan(&p)
		return p
	}
	if on(newAna) != ana || on(newBen) != ben || on(stranger) != "" {
		t.Fatalf("new faces on %q %q %q, want Ana, Ben and nobody", on(newAna), on(newBen), on(stranger))
	}
	if n := countIn(t, e, `native_faces WHERE source='immich'`); n != 3 {
		t.Fatalf("the moved faces weren't kept as they are: %d", n)
	}
	// a person's photos include the new one
	page, _ := e.a.Search(ctx, library.Query{PersonID: ana})
	if len(page.Items) != 3 {
		t.Fatalf("Ana is on %d photos, want 3", len(page.Items))
	}
	// moving the faces in again keeps their vectors (no reading again)
	before := f.calls["faces"]
	if err := e.a.ImportFaces(ctx, moved[0], []library.ExportFace{{PersonID: ana, X1: box[0], Y1: box[1], X2: box[2], Y2: box[3]}}); err != nil {
		t.Fatal(err)
	}
	e.svc.CatchUpML(ctx, false)
	_ = e.svc.RunPending(ctx)
	if f.calls["faces"] != before {
		t.Fatalf("faces moved in again were read again")
	}
}

func TestNewPeopleFormAndCanBeMergedAndHidden(t *testing.T) {
	e := newEnv(t)
	f := newFakeML()
	withML(e, f, MLSwitches{Faces: true})
	ctx := context.Background()
	for i := 0; i < 4; i++ {
		name := fmt.Sprintf("mia-%d", i)
		photo(t, e, e.a, name, fmt.Sprintf("2025-01-0%dT10:00:00", i+1))
		f.faces[name] = []fakeFace{{mlclient.Box{0.2, 0.2, 0.4, 0.5}, vec(3, 4, float64(i)*0.1)}}
	}
	for i := 0; i < 2; i++ {
		name := fmt.Sprintf("leo-%d", i)
		photo(t, e, e.a, name, fmt.Sprintf("2025-02-0%dT10:00:00", i+1))
		f.faces[name] = []fakeFace{{mlclient.Box{0.2, 0.2, 0.4, 0.5}, vec(6, 7, float64(i)*0.1)}}
	}
	e.svc.CatchUpML(ctx, false)
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	people, _ := e.a.People(ctx, library.PeopleQuery{})
	if people.Total != 1 {
		t.Fatalf("%d people, want 1 (Mia: 4 alike faces; Leo has only 2)", people.Total)
	}
	mia := people.Items[0].ID
	if n := countIn(t, e, `native_faces WHERE person_id=?`, mia); n != 4 {
		t.Fatalf("Mia has %d faces, want 4", n)
	}
	// a third photo of Leo makes him a person
	photo(t, e, e.a, "leo-2", "2025-02-03T10:00:00")
	f.faces["leo-2"] = []fakeFace{{mlclient.Box{0.2, 0.2, 0.4, 0.5}, vec(6, 7, 0.05)}}
	e.svc.CatchUpML(ctx, false)
	_ = e.svc.RunPending(ctx)
	people, _ = e.a.People(ctx, library.PeopleQuery{})
	if people.Total != 2 {
		t.Fatalf("%d people, want 2", people.Total)
	}
	leo := people.Items[0].ID
	if leo == mia {
		leo = people.Items[1].ID
	}
	name := "Mia"
	if _, err := e.a.UpdatePerson(ctx, mia, library.PersonPatch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	// Leo was Mia all along: merged
	p, err := e.a.MergePeople(ctx, mia, []string{leo})
	if err != nil || p.Name != "Mia" {
		t.Fatalf("merge: %v %v", p, err)
	}
	if n := countIn(t, e, `native_faces WHERE person_id=?`, mia); n != 7 {
		t.Fatalf("Mia has %d faces after the merge, want 7", n)
	}
	if _, err := e.a.Person(ctx, leo); err == nil {
		t.Fatal("the merged person is still there")
	}
	// hidden: not in the list, still in the hidden list
	yes := true
	if _, err := e.a.UpdatePerson(ctx, mia, library.PersonPatch{Hidden: &yes}); err != nil {
		t.Fatal(err)
	}
	if people, _ = e.a.People(ctx, library.PeopleQuery{}); people.Total != 0 {
		t.Fatalf("hidden person listed: %+v", people)
	}
	if people, _ = e.a.People(ctx, library.PeopleQuery{Hidden: true}); people.Total != 1 || !people.Items[0].Hidden {
		t.Fatalf("hidden list: %+v", people)
	}
	// someone else can't touch them
	if _, err := e.b.MergePeople(ctx, mia, []string{leo}); err == nil {
		t.Fatal("another person merged Mia")
	}
}

func TestFeaturesSwitchedOnLateAreBackfilled(t *testing.T) {
	e := newEnv(t)
	f := newFakeML()
	sw := MLSwitches{SmartSearch: true}
	e.svc.SetML(f, func() MLSwitches { return sw })
	ctx := context.Background()
	sign := photo(t, e, e.a, "street-sign", "2024-03-01T10:00:00")
	photo(t, e, e.a, "beach", "2024-03-02T10:00:00")
	f.ocr["street-sign"] = "Ulica Ferhadija\nSarajevo"
	e.svc.CatchUpML(ctx, false)
	_ = e.svc.RunPending(ctx)
	if n := countIn(t, e, `native_ml WHERE kind='ocr'`); n != 0 {
		t.Fatalf("text read while switched off: %d", n)
	}
	page, _ := e.a.Search(ctx, library.Query{Text: "sarajevo", Match: "ocr"})
	if len(page.Items) != 0 {
		t.Fatal("text search found something before any text was read")
	}
	sw.OCR = true // switched on later: every photo is read
	if n := e.svc.CatchUpML(ctx, false); n != 2 {
		t.Fatalf("queued %d, want 2", n)
	}
	_ = e.svc.RunPending(ctx)
	page, _ = e.a.Search(ctx, library.Query{Text: "ferhad", Match: "ocr"})
	if len(page.Items) != 1 || page.Items[0].ID != sign {
		t.Fatalf("text search: %v", ids(page))
	}
	// nothing more to do: a second scan queues nothing
	if n := e.svc.CatchUpML(ctx, false); n != 0 {
		t.Fatalf("a second scan queued %d", n)
	}
	// a failed job is tried again by the scan that retries failures
	_, _ = e.st.DB.Exec(`DELETE FROM native_ml WHERE asset_id=? AND kind='ocr'`, sign)
	_, _ = e.st.DB.Exec(`INSERT INTO native_jobs(kind, asset_id, state, attempts, run_after, created_at, updated_at) VALUES('ocr',?,'failed',5,'','','')`, sign)
	if n := e.svc.CatchUpML(ctx, false); n != 0 {
		t.Fatalf("a failed job came back without asking: %d", n)
	}
	e.svc.CatchUpML(ctx, true)
	_ = e.svc.RunPending(ctx)
	if n := countIn(t, e, `native_jobs WHERE kind='ocr'`); n != 0 {
		t.Fatalf("%d text jobs left after the retry", n)
	}
}

func TestPersonThumbnailIsTheFace(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id := photo(t, e, e.a, "portrait", "2024-01-01T10:00:00")
	img := image.NewRGBA(image.Rect(0, 0, 400, 300))
	for y := 0; y < 300; y++ {
		for x := 0; x < 400; x++ {
			c := color.RGBA{0, 0, 200, 255}
			if x >= 200 && x < 280 && y >= 100 && y < 180 {
				c = color.RGBA{250, 200, 150, 255} // the face
			}
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	_ = jpeg.Encode(&b, img, nil)
	_ = os.WriteFile(e.svc.abs(thumbPath(e.a.u.ID, id, "preview")), b.Bytes(), 0o640)
	pid := NewID()
	_ = e.a.ImportPerson(ctx, library.Person{ID: pid, Name: "Ana"})
	_ = e.a.ImportFaces(ctx, id, []library.ExportFace{{PersonID: pid, X1: 0.5, Y1: 100.0 / 300, X2: 0.7, Y2: 180.0 / 300}})
	m, err := e.a.PersonThumbnail(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Body.Close()
	face, err := jpeg.Decode(m.Body)
	if err != nil {
		t.Fatal(err)
	}
	r, g, _, _ := face.At(128, 128).RGBA()
	if face.Bounds().Dx() != 256 || r>>8 < 200 || g>>8 < 150 {
		t.Fatalf("the middle of the face picture isn't the face: %v %d %d", face.Bounds(), r>>8, g>>8)
	}
	if _, err := e.b.PersonThumbnail(ctx, pid); err == nil {
		t.Fatal("someone else saw the face")
	}
	if !strings.Contains(fmt.Sprint(m.Header), "image/jpeg") {
		t.Fatal("not a JPEG")
	}
}
