package native

import (
	"context"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library/librarytest"
)

// TestSharedSuite runs the suite every driver passes (internal/library/librarytest)
// against the Pocket library; Immich runs it in internal/server TestLiveImmich.
func TestSharedSuite(t *testing.T) {
	e := newEnv(t)
	librarytest.Run(t, librarytest.Env{
		A: librarytest.Person{Lib: e.a, Email: "a@example.com"},
		B: librarytest.Person{Lib: e.b, Email: "b@example.com"},
		Settle: func(t *testing.T, _ librarytest.Person, _ ...string) {
			t.Helper()
			if err := e.svc.RunPending(context.Background()); err != nil && e.svc.tools.vips != "" {
				t.Fatalf("library jobs: %v", err)
			}
		},
		Pictures:       e.svc.tools.vips != "",
		MemoriesAtOnce: true,
		MetadataText:   true,
	})
}
