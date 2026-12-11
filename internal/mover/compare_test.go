package mover

import (
	"testing"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// A Pocket library with the ML add-on finds faces while the copy runs: more
// faces and (unnamed) people in the target are not a loss, fewer are, and named
// people must match.
func TestCompareFacesFoundByTarget(t *testing.T) {
	src := library.MoveCounts{Assets: 10, People: 400, NamedPeople: 4, Faces: 4784}
	more := src
	more.People, more.Faces = 460, 6384
	if got := compare(src, more, nil); len(got) != 0 {
		t.Fatalf("more faces/people in the target reported as a mismatch: %v", got)
	}
	fewer := src
	fewer.People, fewer.Faces = 399, 4700
	if got := compare(src, fewer, nil); len(got) != 2 {
		t.Fatalf("fewer faces/people not reported: %v", got)
	}
	named := more
	named.NamedPeople = 5
	if got := compare(src, named, nil); len(got) != 1 {
		t.Fatalf("named people must match: %v", got)
	}
}
