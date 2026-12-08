package native

import (
	"context"
	"fmt"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mlclient"
)

func TestOtherLanguagesWaitForTheirModel(t *testing.T) {
	e := newEnv(t)
	f := newFakeML()
	withML(e, f, MLSwitches{SmartSearch: true, SearchLanguage: mlclient.AnyLanguage})
	ctx := context.Background()
	dog := photo(t, e, e.a, "bruno", "2024-01-01T10:00:00")
	photo(t, e, e.a, "lake", "2024-01-02T10:00:00")
	f.images["bruno"] = vec(0, 1, 0)
	f.images["lake"] = vec(1, 0, 0)
	f.texts[mlclient.AnyLanguage+":pas"] = vec(0, 1, 0.01)
	for _, p := range neutralPrompts {
		f.texts[mlclient.AnyLanguage+":"+p] = vec(7, 6, 0.1)
	}
	e.svc.CatchUpML(ctx, false)
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	f.loadingLang = true
	page, err := e.a.Search(ctx, library.Query{Text: "pas", Match: "smart"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 0 {
		t.Fatalf("while the model loads the metadata search answers (nothing named pas): %v", ids(page))
	}
	if _, _, ok := e.svc.mlReady(ctx, jobEmbed); !ok {
		t.Fatal("a model loading isn't the add-on being down")
	}
	f.loadingLang = false
	page, _ = e.a.Search(ctx, library.Query{Text: "pas", Match: "smart"})
	if len(page.Items) != 1 || page.Items[0].ID != dog {
		t.Fatalf("pas (dog in Serbian): %v, want the dog", ids(page))
	}
}

func TestDuplicatesAreFoundKeptAndTrashed(t *testing.T) {
	e := newEnv(t)
	f := newFakeML()
	sw := MLSwitches{SmartSearch: true}
	e.svc.SetML(f, func() MLSwitches { return sw })
	ctx := context.Background()
	a1 := photo(t, e, e.a, "sunset", "2024-05-01T20:00:00")
	a2 := photo(t, e, e.a, "sunset-copy", "2024-05-01T20:00:01")
	photo(t, e, e.a, "forest", "2024-05-02T10:00:00")
	photo(t, e, e.b, "sunset-b", "2024-05-01T20:00:00") // someone else's copy: never in a's groups
	f.images["sunset"] = vec(2, 3, 0)
	f.images["sunset-copy"] = vec(2, 3, 0.05) // cosine 0.9988
	f.images["forest"] = vec(4, 5, 0)
	f.images["sunset-b"] = vec(2, 3, 0)
	e.svc.CatchUpML(ctx, false)
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	if g, _ := e.a.Duplicates(ctx); len(g) != 0 {
		t.Fatalf("duplicates switched off found %d groups", len(g))
	}
	// switched on late: the photos already read are checked
	sw.Duplicates = true
	e.svc.CatchUpML(ctx, false)
	_ = e.svc.RunPending(ctx)
	groups, err := e.a.Duplicates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || len(groups[0].Assets) != 2 {
		t.Fatalf("groups %+v, want one of the two sunsets", groups)
	}
	if g, _ := e.b.Duplicates(ctx); len(g) != 0 {
		t.Fatalf("b sees %d groups, want none (one photo)", len(g))
	}
	// keep the first, the copy goes to the trash; the group ends
	if err := e.a.ResolveDuplicates(ctx, groups[0].ID, []string{a1}, []string{a2}); err != nil {
		t.Fatal(err)
	}
	if a, _ := e.a.Asset(ctx, a2); a == nil || !a.Trashed {
		t.Fatal("the copy isn't in the trash")
	}
	if g, _ := e.a.Duplicates(ctx); len(g) != 0 {
		t.Fatalf("%d groups after resolving", len(g))
	}
	// a new copy comes in: a new group; keeping both ends it for good
	a3 := photo(t, e, e.a, "sunset-again", "2024-05-01T20:00:02")
	f.images["sunset-again"] = vec(2, 3, 0.02)
	e.svc.CatchUpML(ctx, false)
	_ = e.svc.RunPending(ctx)
	groups, _ = e.a.Duplicates(ctx)
	if len(groups) != 1 || len(groups[0].Assets) != 2 {
		t.Fatalf("the new copy: %+v", groups)
	}
	if err := e.a.ResolveDuplicates(ctx, groups[0].ID, []string{a1, a3}, nil); err != nil {
		t.Fatal(err)
	}
	e.svc.CatchUpML(ctx, false)
	_ = e.svc.RunPending(ctx)
	if g, _ := e.a.Duplicates(ctx); len(g) != 0 {
		t.Fatalf("kept photos came back as duplicates: %+v", g)
	}
	if err := e.a.ResolveDuplicates(ctx, "nope", nil, nil); err == nil {
		t.Fatal("an unknown group was resolved")
	}
}

func TestFacesPutRightByHand(t *testing.T) {
	e := newEnv(t)
	f := newFakeML()
	sw := MLSwitches{Faces: true, FaceMinGroup: 2}
	e.svc.SetML(f, func() MLSwitches { return sw })
	ctx := context.Background()
	var mia []string
	for i := 0; i < 2; i++ {
		name := fmt.Sprintf("mia-%d", i)
		mia = append(mia, photo(t, e, e.a, name, fmt.Sprintf("2025-01-0%dT10:00:00", i+1)))
		f.faces[name] = []fakeFace{{mlclient.Box{0.2, 0.2, 0.4, 0.5}, vec(3, 4, float64(i)*0.1)}}
	}
	// a lamp it takes for a face, and a face it doesn't see at all
	f.faces["mia-0"] = append(f.faces["mia-0"], fakeFace{mlclient.Box{0.7, 0.1, 0.8, 0.2}, vec(5, 6, 0)})
	e.svc.CatchUpML(ctx, false)
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	people, _ := e.a.People(ctx, library.PeopleQuery{})
	if people.Total != 1 {
		t.Fatalf("%d people, want 1 (two alike faces make a person with the setting at 2)", people.Total)
	}
	auto := people.Items[0].ID
	faces, err := e.a.AssetFaces(ctx, mia[1])
	if err != nil || len(faces) != 1 || faces[0].PersonID != auto {
		t.Fatalf("faces on the second photo: %+v %v", faces, err)
	}
	// the face is someone new: a person made for it, the face put on them by hand
	ana, err := e.a.CreatePerson(ctx, "Ana")
	if err != nil {
		t.Fatal(err)
	}
	if fc, err := e.a.SetFacePerson(ctx, faces[0].ID, ana.ID); err != nil || fc.PersonID != ana.ID || !fc.Manual || fc.PersonName != "Ana" {
		t.Fatalf("set the face: %+v %v", fc, err)
	}
	// the lamp isn't a face
	lamp := ""
	all, _ := e.a.AssetFaces(ctx, mia[0])
	for _, x := range all {
		if x.Box[0] > 0.6 {
			lamp = x.ID
		}
	}
	if lamp == "" {
		t.Fatalf("the lamp wasn't found: %+v", all)
	}
	if err := e.a.RemoveFace(ctx, lamp); err != nil {
		t.Fatal(err)
	}
	// a face drawn by hand, of Ana
	f.faces["mia-0"] = append(f.faces["mia-0"], fakeFace{mlclient.Box{0.5, 0.5, 0.6, 0.7}, vec(3, 4, 0.05)})
	drawn, err := e.a.AddFace(ctx, mia[0], [4]float64{0.5, 0.5, 0.6, 0.7}, ana.ID)
	if err != nil || drawn.PersonID != ana.ID {
		t.Fatalf("add a face: %+v %v", drawn, err)
	}
	// the faces are read again (a new model, say): nothing put right by hand moves, the lamp stays gone
	_, _ = e.st.DB.Exec(`DELETE FROM native_ml WHERE kind='faces'`)
	e.svc.CatchUpML(ctx, false)
	if err := e.svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	if fc, _, _ := e.a.face(ctx, faces[0].ID); fc == nil || fc.PersonID != ana.ID {
		t.Fatalf("the face put on Ana moved: %+v", fc)
	}
	all, _ = e.a.AssetFaces(ctx, mia[0])
	for _, x := range all {
		if x.Box[0] > 0.6 {
			t.Fatalf("the lamp came back: %+v", all)
		}
	}
	if n := countIn(t, e, `native_faces WHERE id=? AND embedding IS NOT NULL`, drawn.ID); n != 1 {
		t.Fatal("the drawn face wasn't read")
	}
	// Ana's picture is her face on the first photo
	if _, err := e.a.UpdatePerson(ctx, ana.ID, library.PersonPatch{CoverAssetID: &mia[0]}); err != nil {
		t.Fatal(err)
	}
	if n := countIn(t, e, `native_people WHERE id=? AND face_id=?`, ana.ID, drawn.ID); n != 1 {
		t.Fatal("the cover wasn't set")
	}
	if _, err := e.a.UpdatePerson(ctx, ana.ID, library.PersonPatch{CoverAssetID: &mia[1]}); err != nil {
		t.Fatal(err)
	}
	other := photo(t, e, e.a, "nobody", "2025-03-01T10:00:00")
	if _, err := e.a.UpdatePerson(ctx, ana.ID, library.PersonPatch{CoverAssetID: &other}); err == nil {
		t.Fatal("a photo she isn't on became her cover")
	}
	// someone else can't touch a's faces
	if _, err := e.b.SetFacePerson(ctx, faces[0].ID, ""); err == nil {
		t.Fatal("b changed a's face")
	}
	// on nobody: the person the faces job made, now without faces, goes
	for _, x := range all {
		if x.PersonID == auto {
			if _, err := e.a.SetFacePerson(ctx, x.ID, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := e.a.Person(ctx, auto); err == nil {
		t.Fatal("the empty unnamed person is still there")
	}
}

// A new face goes on a person when it is like their faces taken together, not
// when it is like one of them: a face like Ana's side view only isn't Ana.
func TestFacesMatchThePersonNotTheirClosestFace(t *testing.T) {
	e := newEnv(t)
	f := newFakeML()
	withML(e, f, MLSwitches{Faces: true})
	ctx := context.Background()
	box := mlclient.Box{0.2, 0.2, 0.4, 0.5}
	add := func(name, at string, turn float64) string {
		id := photo(t, e, e.a, name, at)
		f.faces[name] = []fakeFace{{box, vec(0, 1, turn)}}
		e.svc.CatchUpML(ctx, false)
		if err := e.svc.RunPending(ctx); err != nil {
			t.Fatal(err)
		}
		var p string
		_ = e.st.DB.QueryRow(`SELECT COALESCE(person_id,'') FROM native_faces WHERE asset_id=?`, id).Scan(&p)
		return p
	}
	for i := 0; i < 3; i++ {
		add(fmt.Sprintf("ana-%d", i), fmt.Sprintf("2025-01-0%dT10:00:00", i+1), float64(i)*0.05)
	}
	people, _ := e.a.People(ctx, library.PeopleQuery{})
	if people.Total != 1 {
		t.Fatalf("%d people, want 1", people.Total)
	}
	ana := people.Items[0].ID
	// her side view: 0.58 to her centroid
	if p := add("ana-side", "2025-01-05T10:00:00", 1.0); p != ana {
		t.Fatalf("Ana's side view went to %q", p)
	}
	// 0.54 to the side view, but -0.16 to Ana taken together: nobody
	if p := add("stranger", "2025-01-06T10:00:00", 2.0); p != "" {
		t.Fatalf("a face like only Ana's side view went to %q", p)
	}
	if p := add("ana-again", "2025-01-07T10:00:00", 0.3); p != ana {
		t.Fatalf("Ana's face went to %q", p)
	}
}

func TestRegroupFacesWithNewSettings(t *testing.T) {
	e := newEnv(t)
	f := newFakeML()
	sw := MLSwitches{Faces: true}
	e.svc.SetML(f, func() MLSwitches { return sw })
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		name := fmt.Sprintf("leo-%d", i)
		photo(t, e, e.a, name, fmt.Sprintf("2025-02-0%dT10:00:00", i+1))
		f.faces[name] = []fakeFace{{mlclient.Box{0.2, 0.2, 0.4, 0.5}, vec(6, 7, float64(i)*0.1)}}
	}
	e.svc.CatchUpML(ctx, false)
	_ = e.svc.RunPending(ctx)
	if p, _ := e.a.People(ctx, library.PeopleQuery{}); p.Total != 0 {
		t.Fatalf("%d people from 2 faces, want 0 at the default 3", p.Total)
	}
	sw.FaceMinGroup = 2
	n, err := e.svc.RegroupFaces(ctx)
	if err != nil || n != 2 {
		t.Fatalf("regroup: %d %v", n, err)
	}
	if p, _ := e.a.People(ctx, library.PeopleQuery{}); p.Total != 1 {
		t.Fatalf("%d people after regrouping, want 1", p.Total)
	}
}

func TestSettingsStayInRange(t *testing.T) {
	w := MLSwitches{SearchCutoff: 0.5, FaceMatch: 0.01, FaceMinGroup: 50, DuplicateMatch: 0.5, SearchLanguage: "klingon"}.Normalized()
	if w.SearchCutoff != 0.04 || w.FaceMatch != 0.3 || w.FaceMinGroup != 10 || w.DuplicateMatch != 0.95 || w.SearchLanguage != mlclient.English {
		t.Fatalf("%+v", w)
	}
	d := MLSwitches{}.Normalized()
	if d.SearchCutoff != DefaultSearchCutoff || d.FaceMatch != DefaultFaceMatch || d.FaceMinGroup != DefaultFaceMinGroup || d.DuplicateMatch != DefaultDuplicateMatch {
		t.Fatalf("defaults: %+v", d)
	}
}
