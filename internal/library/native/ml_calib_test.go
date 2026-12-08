//go:build mlreal

package native

// Calibrating face matching on real faces (docs/ml.md, "How the 0.45
// was chosen"). Every face of a faces.tsv set is read by the add-on from
// Immich's own box; then a third of each person's faces are held out and
// matched against the rest, by the old rule (the single closest face), by the
// faceMatcher the faces job uses (the closest person's centroid) and by a few
// rules in between, at several thresholds. Nothing fails here: it logs the
// tables the thresholds were picked from.
//
//	PPML_URL, PPML_SET, PPML_ROOT  as for TestRealFacesLandOnMovedPeople
//	PPML_VECS  a file: the vectors read are kept there and read from there next time
//
// go test -tags mlreal -run TestRealFaceMatchCalibration -v ./internal/library/native/

import (
	"context"
	"encoding/gob"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/mlclient"
)

type calibFace struct {
	ID, Asset, Label string // Label: a name, "#group" (Immich's unnamed person) or "" (on nobody in Immich)
	Vec              []float32
}

func named(label string) bool { return label != "" && !strings.HasPrefix(label, "#") }

// a rule says whose a face is ("" nobody), from the faces it was given
type matchRule interface {
	closest(v []float32) string
	add(person string, v []float32)
}

type ruleKind struct {
	name string
	make func(th float32) matchRule
}

// The rules compared: the old one, the faces job's, and two in between that
// were tried (the closest face when the face is also this close to that
// person's centroid; the mean of the person's three closest faces).
var calibRules = []ruleKind{
	{"closest face", func(th float32) matchRule { return &nearestRule{th: th} }},
	{"centroid", func(th float32) matchRule { return newCentroidRule(th) }},
	{"face.45+cent", func(th float32) matchRule {
		return &guardedRule{near: nearestRule{th: 0.45}, cent: newCentroidRule(-2), guard: th}
	}},
	{"top-3 mean", func(th float32) matchRule { return &topRule{th: th, k: 3, by: map[string][][]float32{}} }},
}

var calibGrid = map[string][]float32{
	"closest face": {0.40, 0.45, 0.50},
	"centroid":     {0.30, 0.35, 0.40, 0.45, 0.50, 0.55, 0.60, 0.65},
	"face.45+cent": {0.20, 0.30, 0.35, 0.40},
	"top-3 mean":   {0.40, 0.45, 0.50},
}

func TestRealFaceMatchCalibration(t *testing.T) {
	url, set, root := os.Getenv("PPML_URL"), os.Getenv("PPML_SET"), os.Getenv("PPML_ROOT")
	if set == "" {
		t.Skip("PPML_SET (and PPML_URL, PPML_ROOT unless PPML_VECS has the vectors)")
	}
	all := calibVectors(t, url, set, root, os.Getenv("PPML_VECS"))

	// a third of each person's faces is held out (every third, in a fixed shuffled order)
	byLabel := map[string][]calibFace{}
	for _, f := range all {
		byLabel[f.Label] = append(byLabel[f.Label], f)
	}
	held := map[string]bool{}
	for l, fs := range byLabel {
		if l == "" {
			continue
		}
		sort.Slice(fs, func(i, j int) bool { return hashOf(fs[i].ID) < hashOf(fs[j].ID) })
		for i, f := range fs {
			if i%3 == 2 {
				held[f.ID] = true
			}
		}
	}
	nNamed, nGroups := 0, 0
	for l, fs := range byLabel {
		if named(l) {
			nNamed++
			t.Logf("  %s: %d faces", l, len(fs))
		} else if l != "" {
			nGroups++
		}
	}
	t.Logf("%d faces read: %d named people, %d unnamed groups, %d faces on nobody in Immich", len(all), nNamed, nGroups, len(byLabel[""]))
	grid := calibGrid

	// A: the named people are the references; their held-out faces and every face of someone else are matched
	var refs, test, others []calibFace
	for _, f := range all {
		switch {
		case named(f.Label) && held[f.ID]:
			test = append(test, f)
		case named(f.Label):
			refs = append(refs, f)
		case f.Label != "":
			others = append(others, f)
		}
	}
	t.Logf("A. references: %d faces of the named people; held out: %d; others (Immich's unnamed people): %d", len(refs), len(test), len(others))
	scoreDistributions(t, refs, test, others)
	t.Log("rule                  | named held-out: right / wrong / nobody | others pulled onto a named person")
	for _, k := range calibRules {
		for _, th := range grid[k.name] {
			r, w, n, p := evalRule(withRefs(k.make(th), refs), test, others)
			t.Logf("%-13s ≥ %.2f  | %3d / %d / %2d | %2d of %d", k.name, th, r, w, n, p, len(others))
		}
	}

	// B: everyone Immich grouped is a reference (as in a move); every held-out face is matched
	refs, test = nil, nil
	for _, f := range all {
		switch {
		case f.Label == "":
		case held[f.ID]:
			test = append(test, f)
		default:
			refs = append(refs, f)
		}
	}
	size := map[string]int{}
	for _, r := range refs {
		size[r.Label]++
	}
	t.Logf("B. references: %d faces of all %d people; held out: %d", len(refs), nNamed+nGroups, len(test))
	t.Log("rule                  | held-out: right / wrong / nobody")
	for _, k := range calibRules {
		for _, th := range grid[k.name] {
			m := withRefs(k.make(th), refs)
			r, w, n, _ := evalRule(m, test, nil)
			t.Logf("%-13s ≥ %.2f  | %3d / %2d / %2d", k.name, th, r, w, n)
			for _, f := range test {
				if p := m.closest(f.Vec); p != "" && p != f.Label && (th == 0.45 || th == 0.55) {
					t.Logf("    wrong: %s (%d references) went to %s (%d): %s", f.Label, size[f.Label], p, size[p], f.ID)
				}
			}
		}
	}

	// C: the faces job itself, one face at a time in a shuffled order: the
	// named people moved in, everything else comes as new faces, matched or
	// grouped into new people (3 alike faces)
	refs = nil
	var stream []calibFace
	for _, f := range all {
		if named(f.Label) && !held[f.ID] {
			refs = append(refs, f)
		} else {
			stream = append(stream, f)
		}
	}
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(stream), func(i, j int) { stream[i], stream[j] = stream[j], stream[i] })
	t.Logf("C. %d faces moved in, %d new faces one by one", len(refs), len(stream))
	t.Log("rule / group           | named held-out: right / wrong / in a new person / nobody | others on a named person | new people, faces in them, faces of someone else in them")
	for _, k := range calibRules {
		for _, th := range grid[k.name] {
			for _, group := range []float32{0.40, 0.45, 0.50, 0.55} {
				s := simulate(k.make(th), refs, stream, group)
				t.Logf("%-13s ≥ %.2f / %.2f | %3d / %d / %2d / %2d | %3d | %2d people, %3d faces, %2d of someone else", k.name, th, group, s.right, s.wrong, s.newPerson, s.nobody, s.pulled, s.people, s.inNew, s.impure)
				if th == 0.45 && group == 0.45 {
					var from []string
					for k, n := range s.pulledFrom {
						from = append(from, fmt.Sprintf("%s ×%d", k, n))
					}
					sort.Strings(from)
					t.Logf("    others on a named person: %s", strings.Join(from, ", "))
				}
			}
		}
	}
}

func hashOf(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	return h.Sum64()
}

// calibVectors reads every face of the set with the add-on, from Immich's box (or from the file kept).
func calibVectors(t *testing.T, url, set, root, keep string) []calibFace {
	var all []calibFace
	if keep != "" {
		if f, err := os.Open(keep); err == nil {
			defer f.Close()
			if err := gob.NewDecoder(f).Decode(&all); err != nil {
				t.Fatal(err)
			}
			return all
		}
	}
	if url == "" {
		t.Skip("PPML_URL")
	}
	faces, paths, assets := readFaceSet(t, set, root)
	ml := mlclient.New(url, "")
	ctx := context.Background()
	unread := 0
	for _, a := range assets {
		img, err := os.ReadFile(paths[a])
		if err != nil {
			t.Fatal(err)
		}
		var boxes []mlclient.Box
		for _, sf := range faces[a] {
			boxes = append(boxes, sf.box)
		}
		res, err := ml.Faces(ctx, img, boxes)
		if err != nil {
			t.Fatalf("%s: %v", a, err)
		}
		for i, sf := range faces[a] {
			if i >= len(res.Given) || len(res.Given[i].Embedding) == 0 {
				unread++
				continue
			}
			all = append(all, calibFace{ID: fmt.Sprintf("%s/%d", a, i), Asset: a, Label: sf.person, Vec: unitVec(res.Given[i].Embedding)})
		}
	}
	t.Logf("%d photos read, %d boxes the add-on couldn't read", len(assets), unread)
	if keep != "" {
		f, err := os.Create(keep)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := gob.NewEncoder(f).Encode(all); err != nil {
			t.Fatal(err)
		}
	}
	return all
}

// nearestRule is the rule before centroids: the person of the closest single face.
type nearestRule struct {
	th    float32
	faces []calibFace
}

func (r *nearestRule) add(p string, v []float32) {
	r.faces = append(r.faces, calibFace{Label: p, Vec: v})
}

func (r *nearestRule) closest(v []float32) string {
	best, bestSim := "", r.th
	for _, f := range r.faces {
		if sim := dot(v, f.Vec); sim >= bestSim {
			best, bestSim = f.Label, sim
		}
	}
	return best
}

// guardedRule is the closest face, when the face is also close enough to that person's centroid.
type guardedRule struct {
	near  nearestRule
	cent  *faceMatcher
	guard float32
}

func (r *guardedRule) add(p string, v []float32) { r.near.add(p, v); r.cent.add(p, v) }

func (r *guardedRule) closest(v []float32) string {
	p := r.near.closest(v)
	if p == "" {
		return ""
	}
	if c := r.cent.people[p]; dot(v, c.sum)/c.norm >= r.guard {
		return p
	}
	return ""
}

// topRule is the person whose k closest faces are closest on average.
type topRule struct {
	th float32
	k  int
	by map[string][][]float32
}

func (r *topRule) add(p string, v []float32) { r.by[p] = append(r.by[p], v) }

func (r *topRule) closest(v []float32) string {
	best, bestSim := "", r.th
	for p, fs := range r.by {
		s := make([]float32, len(fs))
		for i, f := range fs {
			s[i] = dot(v, f)
		}
		sort.Slice(s, func(i, j int) bool { return s[i] > s[j] })
		n := min(r.k, len(s))
		var sum float32
		for _, x := range s[:n] {
			sum += x
		}
		if m := sum / float32(n); m >= bestSim {
			best, bestSim = p, m
		}
	}
	return best
}

// newCentroidRule is the faces job's faceMatcher.
func newCentroidRule(th float32) *faceMatcher {
	return &faceMatcher{match: th, people: map[string]*centroid{}}
}

func withRefs(m matchRule, refs []calibFace) matchRule {
	for _, r := range refs {
		m.add(r.Label, r.Vec)
	}
	return m
}

func evalRule(m matchRule, test, others []calibFace) (right, wrong, nobody, pulled int) {
	for _, f := range test {
		switch p := m.closest(f.Vec); p {
		case f.Label:
			right++
		case "":
			nobody++
		default:
			wrong++
		}
	}
	for _, f := range others {
		if m.closest(f.Vec) != "" {
			pulled++
		}
	}
	return
}

// scoreDistributions logs how close held-out faces are to their own person and
// to the closest other one, by closest face and by centroid.
func scoreDistributions(t *testing.T, refs, test, others []calibFace) {
	m := newCentroidRule(0)
	withRefs(m, refs)
	var ownC, otherC, ownN, otherN, othersC, othersN []float64
	perOwn, perNear := map[string][]float64{}, map[string][]float64{}
	for _, f := range test {
		bestOtherC, bestOtherN, bestOwnN := -1.0, -1.0, -1.0
		for p, c := range m.people {
			s := float64(dot(f.Vec, c.sum) / c.norm)
			if p == f.Label {
				ownC = append(ownC, s)
				perOwn[p] = append(perOwn[p], s)
			} else {
				bestOtherC = max(bestOtherC, s)
			}
		}
		for _, r := range refs {
			s := float64(dot(f.Vec, r.Vec))
			if r.Label == f.Label {
				bestOwnN = max(bestOwnN, s)
			} else {
				bestOtherN = max(bestOtherN, s)
			}
		}
		perNear[f.Label] = append(perNear[f.Label], bestOwnN)
		otherC, ownN, otherN = append(otherC, bestOtherC), append(ownN, bestOwnN), append(otherN, bestOtherN)
	}
	for _, f := range others {
		bc, bn := -1.0, -1.0
		for _, c := range m.people {
			bc = max(bc, float64(dot(f.Vec, c.sum)/c.norm))
		}
		for _, r := range refs {
			bn = max(bn, float64(dot(f.Vec, r.Vec)))
		}
		othersC, othersN = append(othersC, bc), append(othersN, bn)
	}
	t.Log("scores (min / p5 / median / p95 / p99 / max)")
	t.Logf("  held-out face to own person's centroid:     %s", pct(ownC))
	t.Logf("  held-out face to closest other centroid:    %s", pct(otherC))
	t.Logf("  other people's faces to closest centroid:   %s", pct(othersC))
	t.Logf("  held-out face to own person's closest face: %s", pct(ownN))
	t.Logf("  held-out face to closest other's face:      %s", pct(otherN))
	t.Logf("  other people's faces to closest face:       %s", pct(othersN))
	for l := range perOwn {
		t.Logf("  %s: own centroid %s; own closest face %s", l, pct(perOwn[l]), pct(perNear[l]))
	}
}

func pct(v []float64) string {
	if len(v) == 0 {
		return "-"
	}
	sort.Float64s(v)
	at := func(p float64) float64 { return v[min(len(v)-1, int(p*float64(len(v))))] }
	return fmt.Sprintf("%.2f / %.2f / %.2f / %.2f / %.2f / %.2f", v[0], at(0.05), at(0.5), at(0.95), at(0.99), v[len(v)-1])
}

type simResult struct {
	right, wrong, newPerson, nobody int            // named held-out faces
	pulled                          int            // others' faces put on a named person
	pulledFrom                      map[string]int // Immich's person → their faces put on a named person
	people, inNew, impure           int            // new people, faces in them, faces in them not of the person most of them are
}

// simulate runs the faces job's matching (assignFaces without the database)
// over a stream of new faces, with a rule for matching and the faceMatcher's
// grouping of unknown faces.
func simulate(m matchRule, refs, stream []calibFace, group float32) simResult {
	label := map[string]string{} // face → its label
	var list []faceVec
	for _, r := range refs {
		list = append(list, faceVec{id: r.ID, person: "named:" + r.Label, vec: r.Vec})
		label[r.ID] = r.Label
		m.add("named:"+r.Label, r.Vec)
	}
	g := &faceMatcher{group: group}
	at := map[string]int{}
	n := 0
	for _, f := range stream {
		label[f.ID] = f.Label
		fv := faceVec{id: f.ID, vec: f.Vec}
		at[f.ID] = len(list)
		list = append(list, fv)
		if best := m.closest(fv.vec); best != "" {
			list[at[f.ID]].person = best
			m.add(best, fv.vec)
			continue
		}
		alike := g.alike(fv, list)
		if len(alike) < 3 {
			continue
		}
		n++
		pid := fmt.Sprintf("new:%d", n)
		for _, x := range alike {
			list[at[x.id]].person = pid
			m.add(pid, x.vec)
		}
	}
	s := simResult{pulledFrom: map[string]int{}}
	members := map[string]map[string]int{} // new person → label → faces
	for _, f := range list {
		if strings.HasPrefix(f.person, "new:") {
			if members[f.person] == nil {
				members[f.person] = map[string]int{}
			}
			members[f.person][label[f.id]]++
		}
	}
	for _, f := range stream {
		p := list[at[f.ID]].person
		if named(f.Label) {
			switch {
			case p == "named:"+f.Label:
				s.right++
			case strings.HasPrefix(p, "named:"):
				s.wrong++
			case p != "":
				s.newPerson++
			default:
				s.nobody++
			}
		} else if f.Label != "" && strings.HasPrefix(p, "named:") {
			s.pulled++
			s.pulledFrom[f.Label+" → "+strings.TrimPrefix(p, "named:")]++
		}
	}
	s.people = len(members)
	for _, byLabel := range members {
		most, total := 0, 0
		for l, c := range byLabel {
			total += c
			if l != "" {
				most = max(most, c)
			}
		}
		s.inNew += total
		s.impure += total - most - byLabel[""] // Immich's faces on nobody aren't counted either way
	}
	return s
}
