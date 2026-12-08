//go:build mlreal

package native

// The ML add-on against real photos (make test-ml, docs/ml.md): a library
// moved in from Immich (photos with their face boxes and people) and a test
// batch of new photos of the same people, uploaded without faces. The real
// add-on reads the moved boxes (a reference for each person) and finds the
// faces in the test batch; every face of a named person in the test batch must
// land on that person, or on nobody, never on someone else.
//
//	PPML_URL   the add-on (http://127.0.0.1:13003)
//	PPML_SET   faces.tsv: asset, preview path, person ("" = nobody), x1, y1, x2, y2 (fractions)
//	PPML_ROOT  where the paths in the set are (they start with /data/)
//	PPML_KEEP  leave the library here (DATA_DIR layout) to open it in the app afterwards

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/mlclient"
	"github.com/abjelosevic88/pocket-homelab-photos/internal/store"
	"golang.org/x/crypto/bcrypt"
)

type setFace struct {
	person string
	box    mlclient.Box
}

func TestRealFacesLandOnMovedPeople(t *testing.T) {
	url, set, root := os.Getenv("PPML_URL"), os.Getenv("PPML_SET"), os.Getenv("PPML_ROOT")
	if url == "" || set == "" {
		t.Skip("PPML_URL and PPML_SET")
	}
	ctx := context.Background()
	faces, paths, assets := readFaceSet(t, set, root)

	dir := os.Getenv("PPML_KEEP")
	if dir == "" {
		dir = t.TempDir()
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	st, err := store.Open(filepath.Join(dir, "pocket-photos.db"), log)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	hash, _ := bcrypt.GenerateFromPassword([]byte("pocket-ml-test"), bcrypt.MinCost)
	if err := st.CreateUser(ctx, &store.User{Email: "owner@test.local", Name: "Owner", Role: "admin", PasswordHash: string(hash)}); err != nil {
		t.Fatal(err)
	}
	_, _ = st.DB.Exec(`INSERT INTO settings(key,value) VALUES('setup_complete','1') ON CONFLICT(key) DO NOTHING`)
	u, _ := st.GetUserByEmail(ctx, "owner@test.local")
	svc, err := Open(Options{Dir: filepath.Join(dir, "library"), W: st.DB, R: st.Read, Log: log, Timezone: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	ml := mlclient.New(url, "")
	svc.SetML(ml, func() MLSwitches { return MLSwitches{SmartSearch: true, Faces: true, OCR: true} })
	l := svc.For(User{ID: u.ID, Email: u.Email})

	// every third photo of each named person is the test batch; the rest came with the move
	test := map[string]bool{}
	seen := map[string]int{}
	for _, a := range assets {
		main := ""
		for _, sf := range faces[a] {
			if sf.person != "" && !strings.HasPrefix(sf.person, "#") {
				main = sf.person
				break
			}
		}
		seen[main]++
		if main != "" && seen[main]%3 == 0 {
			test[a] = true
		}
	}
	people := map[string]string{} // label → person ID
	ids := map[string]string{}    // set asset → library ID
	for _, a := range assets {
		b, err := os.ReadFile(paths[a])
		if err != nil {
			t.Fatal(err)
		}
		up, err := l.Upload(ctx, library.Upload{Name: a + ".jpg", Body: bytes.NewReader(b), Taken: time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)})
		if err != nil {
			t.Fatal(err)
		}
		ids[a] = up.ID
		if test[a] {
			continue
		}
		var ef []library.ExportFace
		for _, sf := range faces[a] {
			if sf.person == "" {
				continue // a face Immich put on nobody isn't moved
			}
			pid, ok := people[sf.person]
			if !ok {
				pid = NewID()
				name := sf.person
				if strings.HasPrefix(name, "#") {
					name = ""
				}
				if err := l.ImportPerson(ctx, library.Person{ID: pid, Name: name}); err != nil {
					t.Fatal(err)
				}
				people[sf.person] = pid
			}
			ef = append(ef, library.ExportFace{PersonID: pid, X1: sf.box[0], Y1: sf.box[1], X2: sf.box[2], Y2: sf.box[3]})
		}
		if err := l.ImportFaces(ctx, up.ID, ef); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d photos (%d in the test batch), %d people moved in", len(assets), len(test), len(people))
	start := time.Now()
	if err := svc.RunPending(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("pictures and ML read in %s", time.Since(start).Round(time.Second))
	if n := countRows(t, st, `native_ml WHERE kind='faces'`); n != len(assets) {
		t.Fatalf("faces read on %d photos of %d", n, len(assets))
	}
	if n := countRows(t, st, `native_faces WHERE source='immich' AND person_id IS NOT NULL AND embedding IS NULL`); n > 0 {
		t.Logf("%d moved faces couldn't be read", n)
	}

	label := map[string]string{}
	for k, v := range people {
		label[v] = k
	}
	right, wrong, nobody, notFound, others := 0, 0, 0, 0, 0
	for a := range test {
		rows, err := st.DB.Query(`SELECT x1, y1, x2, y2, COALESCE(person_id,'') FROM native_faces WHERE asset_id=?`, ids[a])
		if err != nil {
			t.Fatal(err)
		}
		type nf struct {
			box    mlclient.Box
			person string
		}
		var found []nf
		for rows.Next() {
			var x nf
			_ = rows.Scan(&x.box[0], &x.box[1], &x.box[2], &x.box[3], &x.person)
			found = append(found, x)
		}
		rows.Close()
		for _, sf := range faces[a] {
			best, bestIoU := -1, 0.3
			for i, x := range found {
				if v := boxIoU(sf.box, x.box); v > bestIoU {
					best, bestIoU = i, v
				}
			}
			if sf.person == "" || strings.HasPrefix(sf.person, "#") {
				// someone else (unnamed in Immich, or on nobody there): not on a named person
				if best >= 0 && named(label[found[best].person]) {
					others++
					t.Logf("someone else (%q) on %s went to %q", sf.person, a, label[found[best].person])
				}
				continue
			}
			switch {
			case best < 0:
				notFound++
			case found[best].person == people[sf.person]:
				right++
			case found[best].person == "":
				nobody++
			default:
				wrong++
				t.Logf("WRONG: %s on %s went to %q", sf.person, a, label[found[best].person])
			}
		}
	}
	t.Logf("test batch, faces of named people: right %d, wrong %d, on nobody %d, not found by the add-on %d; faces of someone else put on a named person: %d", right, wrong, nobody, notFound, others)
	if wrong > 0 || right == 0 || right < 3*(nobody+notFound) {
		t.Fatalf("new faces didn't land on the moved people well enough")
	}
	// smart search answers over the real pictures
	page, err := l.Search(ctx, library.Query{Text: "a person smiling", Match: "smart", Limit: 5})
	if err != nil || len(page.Items) != 5 {
		t.Fatalf("smart search: %v %v", page, err)
	}
	ppl, _ := l.People(ctx, library.PeopleQuery{})
	t.Logf("people listed: %d", ppl.Total)
	for _, p := range ppl.Items[:min(4, len(ppl.Items))] {
		m, err := l.PersonThumbnail(ctx, p.ID)
		if err != nil {
			t.Fatalf("face picture of %q: %v", p.Name, err)
		}
		n, _ := io.Copy(io.Discard, m.Body)
		m.Body.Close()
		t.Logf("%q: face picture %d bytes", p.Name, n)
	}
}

// readFaceSet reads faces.tsv: the faces of each photo, where its preview is,
// and the photos in order.
func readFaceSet(t *testing.T, set, root string) (map[string][]setFace, map[string]string, []string) {
	f, err := os.Open(set)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	faces := map[string][]setFace{}
	paths := map[string]string{}
	var assets []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		c := strings.Split(sc.Text(), "\t")
		if len(c) != 7 {
			continue
		}
		if _, ok := paths[c[0]]; !ok {
			assets = append(assets, c[0])
		}
		paths[c[0]] = filepath.Join(root, strings.TrimPrefix(c[1], "/data/"))
		var b mlclient.Box
		for i := range 4 {
			b[i], _ = strconv.ParseFloat(c[3+i], 64)
		}
		faces[c[0]] = append(faces[c[0]], setFace{c[2], b})
	}
	sort.Strings(assets)
	return faces, paths, assets
}

func countRows(t *testing.T, st *store.Store, from string) int {
	var n int
	if err := st.DB.QueryRow(`SELECT COUNT(1) FROM ` + from).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
