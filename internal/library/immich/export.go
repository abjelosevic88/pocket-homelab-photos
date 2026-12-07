package immich

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// The mover's read side (library.Exporter): a person's whole library on Immich,
// read through Immich's API only (nothing is changed).

var _ library.Exporter = (*Lib)(nil)

// iExport is what the mover reads of an asset: the asset as the UI reads it, and more.
type iExport struct {
	iAsset
	x exportExtra
}

type exportExtra struct {
	Checksum       string `json:"checksum"` // base64 SHA-1
	OriginalPath   string `json:"originalPath"`
	OwnerID        string `json:"ownerId"`
	IsOffline      bool   `json:"isOffline"`
	FileModifiedAt string `json:"fileModifiedAt"`
	UpdatedAt      string `json:"updatedAt"`
	People         []struct {
		ID    string `json:"id"`
		Faces []struct {
			ImageWidth    float64 `json:"imageWidth"`
			ImageHeight   float64 `json:"imageHeight"`
			BoundingBoxX1 float64 `json:"boundingBoxX1"`
			BoundingBoxY1 float64 `json:"boundingBoxY1"`
			BoundingBoxX2 float64 `json:"boundingBoxX2"`
			BoundingBoxY2 float64 `json:"boundingBoxY2"`
		} `json:"faces"`
	} `json:"people"`
	Exif *struct {
		Orientation any `json:"orientation"`
	} `json:"exifInfo"`
	UnassignedFaces []struct{} `json:"unassignedFaces"`
}

func (e *iExport) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &e.iAsset); err != nil {
		return err
	}
	return json.Unmarshal(b, &e.x)
}

// myID is the person's own Immich user ID (assets of others, from partner sharing, aren't theirs to move).
func (l *Lib) myID(ctx context.Context) (string, error) {
	var v struct {
		ID string `json:"id"`
	}
	if err := l.call(ctx, http.MethodGet, "/users/me", nil, &v, "read your account", false); err != nil {
		return "", err
	}
	return v.ID, nil
}

// ExportAssets reads every photo and video the person owns: on the timeline,
// archived, hidden (a Live Photo's moving part), each in and out of the trash.
func (l *Lib) ExportAssets(ctx context.Context, visit func(library.ExportAsset) error) error {
	return l.exportAssets(ctx, visit, true)
}

// ExportAssetsLight is ExportAssets without the face boxes (one call per photo saved).
func (l *Lib) ExportAssetsLight(ctx context.Context, visit func(library.ExportAsset) error) error {
	return l.exportAssets(ctx, visit, false)
}

func (l *Lib) exportAssets(ctx context.Context, visit func(library.ExportAsset) error, faces bool) error {
	me, err := l.myID(ctx)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, vis := range []string{"timeline", "archive", "hidden"} {
		for _, trashed := range []bool{false, true} {
			f := map[string]any{"visibility": map[string]any{"eq": vis}}
			if trashed {
				f["trashedAt"] = map[string]any{"ne": nil}
			} else {
				f["trashedAt"] = map[string]any{"eq": nil}
			}
			cursor := ""
			for {
				body := map[string]any{"filter": f, "size": 1000, "withExif": true, "withPeople": true,
					"orderBy": map[string]string{"field": "fileCreatedAt", "direction": "desc"}}
				if cursor != "" {
					body["cursor"] = cursor
				}
				var v struct {
					Assets struct {
						Items      []iExport `json:"items"`
						NextCursor string    `json:"nextCursor"`
					} `json:"assets"`
				}
				if err := l.call(ctx, http.MethodPost, "/search/metadata", body, &v, "read your library", false); err != nil {
					return fmt.Errorf("%s assets (trash %v): %w", vis, trashed, err)
				}
				var page []library.ExportAsset
				for _, it := range v.Assets.Items {
					if it.x.OwnerID != me || seen[it.ID] {
						continue
					}
					seen[it.ID] = true
					page = append(page, l.export(it, vis, trashed))
				}
				if faces {
					if err := l.readFaces(ctx, page); err != nil {
						return err
					}
				}
				for _, a := range page {
					if err := visit(a); err != nil {
						return err
					}
				}
				if v.Assets.NextCursor == "" || len(v.Assets.Items) == 0 {
					break
				}
				cursor = v.Assets.NextCursor
			}
		}
	}
	return nil
}

func (l *Lib) export(it iExport, vis string, trashed bool) library.ExportAsset {
	x := it.x
	a := library.ExportAsset{Asset: l.asset(it.iAsset), Hidden: vis == "hidden", Offline: x.IsOffline, Edited: it.IsEdited,
		FileModified: instant(x.FileModifiedAt), SourcePath: x.OriginalPath, UnassignedFaces: len(x.UnassignedFaces)}
	a.Archived = vis == "archive"
	a.Trashed = trashed
	if trashed {
		a.TrashedAt = instant(x.UpdatedAt) // Immich doesn't say when; the last change is when it went
	}
	if b, err := base64.StdEncoding.DecodeString(x.Checksum); err == nil && len(b) == 20 {
		a.Checksum = hex.EncodeToString(b)
	}
	if o := x.Exif; o != nil {
		switch v := o.Orientation.(type) {
		case string:
			fmt.Sscan(v, &a.Orientation)
		case float64:
			a.Orientation = int(v)
		}
	}
	for _, p := range x.People {
		for _, f := range p.Faces {
			if f.ImageWidth <= 0 || f.ImageHeight <= 0 {
				continue
			}
			a.Faces = append(a.Faces, library.ExportFace{PersonID: l.pub(library.KindPerson, p.ID),
				X1: f.BoundingBoxX1 / f.ImageWidth, Y1: f.BoundingBoxY1 / f.ImageHeight, X2: f.BoundingBoxX2 / f.ImageWidth, Y2: f.BoundingBoxY2 / f.ImageHeight})
		}
	}
	return a
}

// readFaces fills in each asset's faces, the ones on nobody counted. Immich's
// search names the people in a photo but (since 2.x) leaves out where their faces
// are, so every photo's faces are read on their own, a few at a time. A Live
// Photo's hidden video has none: Immich only looks at the picture.
func (l *Lib) readFaces(ctx context.Context, page []library.ExportAsset) error {
	const workers = 8
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	next := make(chan int)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				faces, unassigned, err := l.facesOf(ctx, l.src(library.KindAsset, page[i].ID))
				if err != nil {
					mu.Lock()
					if first == nil {
						first = fmt.Errorf("faces of %s: %w", page[i].ID, err)
					}
					mu.Unlock()
					continue
				}
				page[i].Faces, page[i].UnassignedFaces = faces, unassigned
			}
		}()
	}
	for i := range page {
		if page[i].Hidden {
			continue
		}
		mu.Lock()
		stop := first != nil
		mu.Unlock()
		if stop {
			break
		}
		next <- i
	}
	close(next)
	wg.Wait()
	return first
}

func (l *Lib) facesOf(ctx context.Context, id string) ([]library.ExportFace, int, error) {
	var in []struct {
		ImageWidth    float64 `json:"imageWidth"`
		ImageHeight   float64 `json:"imageHeight"`
		BoundingBoxX1 float64 `json:"boundingBoxX1"`
		BoundingBoxY1 float64 `json:"boundingBoxY1"`
		BoundingBoxX2 float64 `json:"boundingBoxX2"`
		BoundingBoxY2 float64 `json:"boundingBoxY2"`
		Person        *struct {
			ID string `json:"id"`
		} `json:"person"`
	}
	if err := l.call(ctx, http.MethodGet, "/faces?id="+url.QueryEscape(id), nil, &in, "read the faces in a photo", false); err != nil {
		return nil, 0, err
	}
	var out []library.ExportFace
	unassigned := 0
	for _, f := range in {
		if f.Person == nil || f.Person.ID == "" {
			unassigned++
			continue
		}
		if f.ImageWidth <= 0 || f.ImageHeight <= 0 {
			continue
		}
		out = append(out, library.ExportFace{PersonID: l.pub(library.KindPerson, f.Person.ID),
			X1: f.BoundingBoxX1 / f.ImageWidth, Y1: f.BoundingBoxY1 / f.ImageHeight, X2: f.BoundingBoxX2 / f.ImageWidth, Y2: f.BoundingBoxY2 / f.ImageHeight})
	}
	return out, unassigned, nil
}

// ExportAlbums reads the albums the person owns, with who they are shared with and every photo in them.
func (l *Lib) ExportAlbums(ctx context.Context) ([]library.ExportAlbum, error) {
	var in []struct {
		iAlbum
		CreatedAt string `json:"createdAt"`
		OwnerID   string `json:"ownerId"`
	}
	if err := l.call(ctx, http.MethodGet, "/albums", nil, &in, "list your albums", false); err != nil {
		return nil, err
	}
	me, err := l.myID(ctx)
	if err != nil {
		return nil, err
	}
	var out []library.ExportAlbum
	for _, raw := range in {
		owner := raw.OwnerID
		if owner == "" {
			owner = raw.ownerID()
		}
		if owner != "" && owner != me {
			continue // shared with them: it moves with its owner
		}
		al, err := l.Album(ctx, l.pub(library.KindAlbum, raw.ID))
		if err != nil {
			return nil, err
		}
		x := library.ExportAlbum{Album: *al, CreatedAt: instant(raw.CreatedAt)}
		for _, trashed := range []bool{false, true} {
			f := map[string]any{"albumIds": map[string]any{"any": []string{raw.ID}}}
			if trashed {
				f["trashedAt"] = map[string]any{"ne": nil}
			} else {
				f["trashedAt"] = map[string]any{"eq": nil}
			}
			cursor := ""
			for {
				body := map[string]any{"filter": f, "size": 1000, "withExif": false}
				if cursor != "" {
					body["cursor"] = cursor
				}
				var v searchAnswer
				if err := l.call(ctx, http.MethodPost, "/search/metadata", body, &v, "read the album", false); err != nil {
					return nil, err
				}
				for _, it := range v.Assets.Items {
					x.AssetIDs = append(x.AssetIDs, l.pub(library.KindAsset, it.ID))
				}
				if v.Assets.NextCursor == "" || len(v.Assets.Items) == 0 {
					break
				}
				cursor = v.Assets.NextCursor
			}
		}
		out = append(out, x)
	}
	return out, nil
}

// ExportStacks reads the person's stacks.
func (l *Lib) ExportStacks(ctx context.Context) ([]library.Stack, error) {
	var in []iStack
	if err := l.call(ctx, http.MethodGet, "/stacks", nil, &in, "list your stacks", false); err != nil {
		return nil, err
	}
	out := make([]library.Stack, 0, len(in))
	for _, s := range in {
		st := library.Stack{ID: l.pub(library.KindStack, s.ID), PrimaryID: l.pub(library.KindAsset, s.PrimaryAssetID)}
		st.IDs = append(st.IDs, st.PrimaryID)
		for _, a := range s.Assets {
			if id := l.pub(library.KindAsset, a.ID); id != st.PrimaryID {
				st.IDs = append(st.IDs, id)
			}
		}
		out = append(out, st)
	}
	return out, nil
}

// ExportPeople reads everyone Immich found in the person's photos, the hidden ones too.
func (l *Lib) ExportPeople(ctx context.Context) ([]library.Person, error) {
	var out []library.Person
	for page := 1; page < 1000; page++ {
		var in struct {
			People      []iPerson `json:"people"`
			HasNextPage bool      `json:"hasNextPage"`
		}
		if err := l.call(ctx, http.MethodGet, fmt.Sprintf("/people?size=1000&page=%d&withHidden=true", page), nil, &in, "list the people", false); err != nil {
			return nil, err
		}
		for _, p := range in.People {
			out = append(out, l.person(p))
		}
		if !in.HasNextPage || len(in.People) == 0 {
			break
		}
	}
	return out, nil
}

// OriginalPath maps where Immich keeps an original (inside its container, e.g.
// /data/upload/…) to where this machine sees it: from=to prefixes.
func OriginalPath(p string, from, to string) string {
	if from == "" || !strings.HasPrefix(p, from) {
		return ""
	}
	return to + strings.TrimPrefix(p, from)
}
