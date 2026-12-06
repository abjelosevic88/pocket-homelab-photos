package server

import (
	"net/http"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// handleLibraryStatus is Settings → Library for the Pocket library: what is
// in it, the work still to do, the helpers found, and open backup holds.
func (s *Server) handleLibraryStatus(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"driver": s.driver()}
	if s.driver() != library.DriverNative || s.native == nil {
		writeJSON(w, 200, out)
		return
	}
	c, err := s.native.Counts(r.Context())
	if err != nil {
		s.fail(w, err, "library status")
		return
	}
	out["counts"] = map[string]any{"assets": c.Assets, "images": c.Images, "videos": c.Videos, "trashed": c.Trashed, "bytes": c.Bytes,
		"waiting": c.Waiting, "failed": c.Failed, "jobs": c.Jobs, "failed_jobs": c.FailedJobs}
	out["tools"] = s.native.Tools()
	wl := s.native.WorkerLimits()
	out["workers"] = map[string]int{"metadata": wl.Metadata, "thumbnail": wl.Thumbnail, "video": wl.Video}
	out["free_bytes"] = freeBytes(s.native.Dir())
	if u := userFrom(r.Context()); u != nil && u.Role == "admin" {
		out["dir"] = s.native.Dir()
		if h, err := s.native.Holds(r.Context()); err == nil {
			out["holds"] = h
		}
	}
	writeJSON(w, 200, out)
}
