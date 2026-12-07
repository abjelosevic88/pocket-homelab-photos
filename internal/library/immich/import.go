package immich

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
)

// The mover's write side (library.Importer): a library moved into Immich. Immich
// gives every upload its own ID, so the Pocket ID the photo was published under
// stays the public one and the ID map points it at Immich's (l.ids.Put). Albums,
// stacks and people get the same treatment. Faces are Immich's own: it finds them
// again, and the people are put back by matching the moved face boxes to the
// faces it found (MatchPeople).

var (
	_ library.Importer           = (*Lib)(nil)
	_ library.Settler            = (*Lib)(nil)
	_ library.FaceMatcher        = (*Lib)(nil)
	_ library.LightExporter      = (*Lib)(nil)
	_ library.SharedLinkImporter = (*Lib)(nil)
)

// WithAdmin gives the library a way to sign in as Immich's administrator (the
// bundled Immich's, or a key the admin gave): Settle then watches Immich's job
// queues instead of guessing from the photos.
func (l *Lib) WithAdmin(auth func(context.Context) (string, error)) *Lib {
	l.admin = auth
	return l
}

// have asks Immich whether the person has a file with this SHA-1 already (its ID, "" if not).
func (l *Lib) have(ctx context.Context, sum string) (string, error) {
	m, err := l.Have(ctx, []string{sum})
	if err != nil {
		return "", err
	}
	if id := m[strings.ToLower(sum)]; id != "" {
		return l.src(library.KindAsset, id), nil
	}
	return "", nil
}

// found is what an asset Immich has already means for the one being moved in.
func (l *Lib) found(ctx context.Context, pocketID, immichID string) (*library.Imported, error) {
	switch pub := l.ids.ToPocket(library.KindAsset, l.inst, immichID); {
	case pub == pocketID:
		return &library.Imported{ID: pocketID, Skipped: true}, nil
	case pub != immichID:
		// another moved photo has the same bytes: this ID opens that one
		return &library.Imported{ID: pub, Duplicate: true}, nil
	}
	if err := l.ids.Put(ctx, library.KindAsset, l.inst, pocketID, immichID); err != nil {
		return nil, err
	}
	return &library.Imported{ID: pocketID, Skipped: true}, nil
}

func (l *Lib) ImportAsset(ctx context.Context, a library.ExportAsset, open func() (io.ReadCloser, string, error)) (*library.Imported, error) {
	want := strings.ToLower(a.Checksum)
	if len(want) != 40 {
		return nil, library.Errorf(library.ErrInvalid, "no checksum")
	}
	if id, err := l.have(ctx, want); err != nil {
		return nil, err
	} else if id != "" {
		return l.found(ctx, a.ID, id)
	}
	r, _, err := open()
	if err != nil {
		return nil, err
	}
	defer r.Close()

	created := firstNonEmpty(instant(a.Taken), instant(a.FileModified), instant(a.AddedAt))
	if created == "" {
		if t := wallClock(a.TakenAt); t != "" {
			created = t + "Z"
		} else {
			created = time.Now().UTC().Format(time.RFC3339)
		}
	}
	modified := firstNonEmpty(instant(a.FileModified), created)
	vis := "timeline"
	switch {
	case a.Hidden:
		vis = "hidden"
	case a.Archived:
		vis = "archive"
	}
	name := a.Name
	if name == "" {
		name = "photo"
	}
	h := sha1.New()
	var n int64
	reader, writer := io.Pipe()
	multi := multipart.NewWriter(writer)
	go func() {
		fields := [][2]string{{"fileCreatedAt", created}, {"fileModifiedAt", modified}, {"filename", name},
			{"isFavorite", fmt.Sprint(a.Favorite)}, {"visibility", vis}}
		if a.DurationMS > 0 {
			fields = append(fields, [2]string{"duration", fmt.Sprint(a.DurationMS)})
		}
		var err error
		for _, f := range fields {
			if err = multi.WriteField(f[0], f[1]); err != nil {
				break
			}
		}
		if err == nil {
			var part io.Writer
			if part, err = multi.CreateFormFile("assetData", name); err == nil {
				n, err = io.Copy(io.MultiWriter(part, h), io.LimitReader(r, maxUpload+1))
				if err == nil && n > maxUpload {
					err = fmt.Errorf("the file is larger than 20 GB")
				}
			}
		}
		if err == nil {
			err = multi.Close()
		}
		_ = writer.CloseWithError(err)
	}()
	res, err := l.Do(ctx, http.MethodPost, "/assets", reader, http.Header{"Content-Type": {multi.FormDataContentType()}, "Accept": {"application/json"}})
	if err != nil {
		reader.Close()
		return nil, fmt.Errorf("upload to Immich: %w", err)
	}
	defer res.Body.Close()
	if err := statusErr(res, "add the file", false); err != nil {
		return nil, err
	}
	var v struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := decode(res.Body, &v); err != nil || v.ID == "" {
		return nil, library.Errorf(library.ErrUnavailable, "Immich sent an answer that could not be read")
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		if v.Status != "duplicate" {
			_ = l.call(ctx, http.MethodDelete, "/assets", map[string]any{"ids": []string{v.ID}, "force": true}, nil, "remove the bad copy", false)
		}
		return nil, library.Errorf(library.ErrInvalid, fmt.Sprintf("the original's checksum is %s, the source says %s", got, want))
	}
	if v.Status == "duplicate" {
		return l.found(ctx, a.ID, v.ID)
	}
	if err := l.ids.Put(ctx, library.KindAsset, l.inst, a.ID, v.ID); err != nil {
		return nil, err
	}
	return &library.Imported{ID: a.ID, Bytes: n}, nil
}

// LinkLive pairs a Live Photo's picture with its moving part (Immich hides the video).
func (l *Lib) LinkLive(ctx context.Context, pictureID, videoID string) error {
	return l.call(ctx, http.MethodPut, "/assets/"+url.PathEscape(l.src(library.KindAsset, pictureID)),
		map[string]any{"livePhotoVideoId": l.src(library.KindAsset, videoID)}, nil, "pair the Live Photo", true)
}

// SetPlace puts a place on a photo (one the source has that Immich didn't read from the file).
func (l *Lib) SetPlace(ctx context.Context, id string, lat, lon float64) error {
	return l.call(ctx, http.MethodPut, "/assets/"+url.PathEscape(l.src(library.KindAsset, id)),
		map[string]any{"latitude": lat, "longitude": lon}, nil, "set the place", true)
}

// albumAssetIDs are the Immich IDs of every photo in an album (the trash too).
func (l *Lib) albumAssetIDs(ctx context.Context, sid string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, trashed := range []bool{false, true} {
		f := map[string]any{"albumIds": map[string]any{"any": []string{sid}}}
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
				out[it.ID] = true
			}
			if v.Assets.NextCursor == "" || len(v.Assets.Items) == 0 {
				break
			}
			cursor = v.Assets.NextCursor
		}
	}
	return out, nil
}

type idResult struct {
	ID      string `json:"id"`
	Success bool   `json:"success"`
	Error   string `json:"error"`
}

// ImportAlbum makes the album (or brings one an earlier run made up to date):
// its name, description, photos and the people it is shared with.
func (l *Lib) ImportAlbum(ctx context.Context, a library.ExportAlbum) ([]string, error) {
	var problems []string
	type member struct {
		uid, role string
	}
	want := map[string]member{} // Immich user ID → role
	for _, m := range a.Members {
		if m.Role == "owner" {
			continue
		}
		uid, err := l.userByEmail(ctx, m.Email)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s (%s) has no account on this Immich", firstNonEmpty(m.Email, m.Name), m.Role))
			continue
		}
		role := m.Role
		if role != "editor" {
			role = "viewer"
		}
		want[uid] = member{uid, role}
	}
	ids := l.srcs(library.KindAsset, a.AssetIDs)
	sid := l.src(library.KindAlbum, a.ID)
	var cur struct {
		iAlbum
		AlbumUsers []struct {
			Role string `json:"role"`
			User struct {
				ID string `json:"id"`
			} `json:"user"`
		} `json:"albumUsers"`
	}
	err := l.call(ctx, http.MethodGet, "/albums/"+url.PathEscape(sid)+"?withoutAssets=true", nil, &cur, "read the album", true)
	exists := err == nil
	if err != nil && !isNotFound(err) {
		return problems, err
	}
	if !exists {
		users := []map[string]string{}
		for _, m := range want {
			users = append(users, map[string]string{"userId": m.uid, "role": m.role})
		}
		var made iAlbum
		if err := l.call(ctx, http.MethodPost, "/albums", map[string]any{"albumName": a.Name, "description": a.Description, "albumUsers": users}, &made, "make the album", false); err != nil {
			return problems, err
		}
		if err := l.ids.Put(ctx, library.KindAlbum, l.inst, a.ID, made.ID); err != nil {
			return problems, err
		}
		sid = made.ID
	} else {
		if cur.AlbumName != a.Name || cur.Description != a.Description {
			if err := l.call(ctx, http.MethodPatch, "/albums/"+url.PathEscape(sid), map[string]any{"albumName": a.Name, "description": a.Description}, nil, "rename the album", true); err != nil {
				return problems, err
			}
		}
		have := map[string]string{}
		for _, u := range cur.AlbumUsers {
			if u.Role != "owner" {
				have[u.User.ID] = u.Role
			}
		}
		var add []map[string]string
		for uid, m := range want {
			switch role, ok := have[uid]; {
			case !ok:
				add = append(add, map[string]string{"userId": uid, "role": m.role})
			case role != m.role:
				if err := l.call(ctx, http.MethodPut, "/albums/"+url.PathEscape(sid)+"/user/"+url.PathEscape(uid), map[string]any{"role": m.role}, nil, "change their role", true); err != nil {
					return problems, err
				}
			}
		}
		if len(add) > 0 {
			if err := l.call(ctx, http.MethodPut, "/albums/"+url.PathEscape(sid)+"/users", map[string]any{"albumUsers": add}, nil, "share the album", true); err != nil {
				return problems, err
			}
		}
		for uid := range have {
			if _, ok := want[uid]; !ok {
				if err := l.call(ctx, http.MethodDelete, "/albums/"+url.PathEscape(sid)+"/user/"+url.PathEscape(uid), nil, nil, "take them off the album", true); err != nil {
					return problems, err
				}
			}
		}
	}
	in, err := l.albumAssetIDs(ctx, sid)
	if err != nil {
		return problems, err
	}
	wantIDs := map[string]bool{}
	var add []string
	for _, id := range ids {
		wantIDs[id] = true
		if !in[id] {
			add = append(add, id)
		}
	}
	var drop []string
	for id := range in {
		if !wantIDs[id] {
			drop = append(drop, id)
		}
	}
	missing := 0
	for start := 0; start < len(add); start += 500 {
		chunk := add[start:min(start+500, len(add))]
		var res []idResult
		if err := l.call(ctx, http.MethodPut, "/albums/"+url.PathEscape(sid)+"/assets", map[string]any{"ids": chunk}, &res, "add the photos", true); err != nil {
			return problems, err
		}
		for _, r := range res {
			if !r.Success && r.Error != "duplicate" {
				missing++
			}
		}
	}
	if missing > 0 {
		problems = append(problems, fmt.Sprintf("%d of its photos didn't come over", missing))
	}
	sort.Strings(drop)
	for start := 0; start < len(drop); start += 500 {
		chunk := drop[start:min(start+500, len(drop))]
		if err := l.call(ctx, http.MethodDelete, "/albums/"+url.PathEscape(sid)+"/assets", map[string]any{"ids": chunk}, nil, "take photos out of the album", true); err != nil {
			return problems, err
		}
	}
	if a.CoverID != "" {
		_ = l.call(ctx, http.MethodPatch, "/albums/"+url.PathEscape(sid), map[string]any{"albumThumbnailAssetId": l.src(library.KindAsset, a.CoverID)}, nil, "set the cover", true)
	}
	return problems, nil
}

// ImportStack makes the stack with its top photo first (Immich's top is the first
// it is given); one an earlier run made that has changed is made again.
func (l *Lib) ImportStack(ctx context.Context, st library.Stack) ([]string, error) {
	order := []string{st.PrimaryID}
	for _, id := range st.IDs {
		if id != st.PrimaryID {
			order = append(order, id)
		}
	}
	ids := l.srcs(library.KindAsset, order)
	sid := l.src(library.KindStack, st.ID)
	var cur iStack
	err := l.call(ctx, http.MethodGet, "/stacks/"+url.PathEscape(sid), nil, &cur, "read the stack", true)
	if err == nil {
		same := cur.PrimaryAssetID == ids[0] && len(cur.Assets) == len(ids)
		if same {
			in := map[string]bool{}
			for _, a := range cur.Assets {
				in[a.ID] = true
			}
			for _, id := range ids {
				same = same && in[id]
			}
		}
		if same {
			return nil, nil
		}
		if err := l.call(ctx, http.MethodDelete, "/stacks/"+url.PathEscape(sid), nil, nil, "remake the stack", true); err != nil {
			return nil, err
		}
	} else if !isNotFound(err) {
		return nil, err
	}
	var made iStack
	if err := l.call(ctx, http.MethodPost, "/stacks", map[string]any{"assetIds": ids}, &made, "stack the photos", false); err != nil {
		return []string{"the stack wasn't kept: " + err.Error()}, nil
	}
	if made.PrimaryAssetID != "" && made.PrimaryAssetID != ids[0] {
		_ = l.call(ctx, http.MethodPut, "/stacks/"+url.PathEscape(made.ID), map[string]any{"primaryAssetId": ids[0]}, nil, "set the top photo", true)
	}
	return nil, l.ids.Put(ctx, library.KindStack, l.inst, st.ID, made.ID)
}

// ImportPerson and ImportFaces aren't how people come into Immich: it finds the
// faces itself, and MatchPeople puts the people back on them.
func (l *Lib) ImportPerson(context.Context, library.Person) error { return nil }
func (l *Lib) ImportFaces(context.Context, string, []library.ExportFace) error {
	return nil
}

// ImportSharedLink makes the link again (its public address is Immich's new one).
func (l *Lib) ImportSharedLink(ctx context.Context, s library.SharedLink) error {
	if src := l.src(library.KindLink, s.ID); src != s.ID {
		var cur iLink
		if l.call(ctx, http.MethodGet, "/shared-links/"+url.PathEscape(src), nil, &cur, "read the link", true) == nil {
			return nil
		}
	}
	made, err := l.CreateSharedLink(ctx, library.SharedLinkInput{AlbumID: s.AlbumID, IDs: s.IDs, Label: s.Label, ExpiresAt: s.ExpiresAt,
		AllowDownload: s.AllowDownload, ShowMetadata: s.ShowMetadata})
	if err != nil {
		return err
	}
	return l.ids.Put(ctx, library.KindLink, l.inst, s.ID, made.ID)
}

// ---- waiting for Immich's own work ----

// Settle waits until Immich has made the pictures, read the metadata and looked
// for faces of what was moved in: its job queues are empty (as the
// administrator), or else every photo has its small picture and the faces
// have had a few quiet minutes.
func (l *Lib) Settle(ctx context.Context, progress func(string)) error {
	if progress == nil {
		progress = func(string) {}
	}
	if l.admin != nil {
		if auth, err := l.admin(ctx); err == nil && auth != "" {
			return l.settleQueues(ctx, auth, progress)
		}
	}
	return l.settlePhotos(ctx, progress)
}

func (l *Lib) settleQueues(ctx context.Context, auth string, progress func(string)) error {
	quiet := 0
	last := ""
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.c.Base+"/queues", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		if strings.HasPrefix(auth, "Bearer ") {
			req.Header.Set("Authorization", auth)
		} else {
			req.Header.Set("x-api-key", strings.TrimPrefix(auth, "key "))
		}
		res, err := l.http.Do(req)
		if err != nil {
			return library.Errorf(library.ErrUnavailable, "Immich isn't answering")
		}
		var qs []struct {
			Name       string `json:"name"`
			IsPaused   bool   `json:"isPaused"`
			Statistics struct {
				Active  int `json:"active"`
				Waiting int `json:"waiting"`
				Delayed int `json:"delayed"`
			} `json:"statistics"`
		}
		err = statusErr(res, "read Immich's jobs", false)
		if err == nil {
			err = json.NewDecoder(res.Body).Decode(&qs)
		}
		res.Body.Close()
		if err != nil {
			return l.settlePhotos(ctx, progress) // an Immich without /queues: watch the photos instead
		}
		busy := []string{}
		for _, q := range qs {
			if q.IsPaused {
				continue
			}
			if n := q.Statistics.Active + q.Statistics.Waiting + q.Statistics.Delayed; n > 0 {
				busy = append(busy, fmt.Sprintf("%s %d", q.Name, n))
			}
		}
		if len(busy) == 0 {
			quiet++
			if quiet >= 3 {
				return nil
			}
		} else {
			quiet = 0
			sort.Strings(busy)
			if line := "Immich is working: " + strings.Join(busy, ", "); line != last {
				progress(line)
				last = line
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func (l *Lib) settlePhotos(ctx context.Context, progress func(string)) error {
	for {
		waiting := 0
		err := l.ExportAssetsLight(ctx, func(a library.ExportAsset) error {
			if a.Thumbhash == "" && !a.Hidden {
				waiting++
			}
			return nil
		})
		if err != nil {
			return err
		}
		if waiting == 0 {
			break
		}
		progress(fmt.Sprintf("Immich is still making pictures for %d photos", waiting))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
	// faces come after the pictures; without the administrator there is no
	// telling when they are done, so give Immich a few quiet minutes
	progress("Immich is looking for faces")
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(3 * time.Minute):
	}
	return nil
}

// ---- people ----

type iFace struct {
	ID          string  `json:"id"`
	ImageWidth  float64 `json:"imageWidth"`
	ImageHeight float64 `json:"imageHeight"`
	X1          float64 `json:"boundingBoxX1"`
	Y1          float64 `json:"boundingBoxY1"`
	X2          float64 `json:"boundingBoxX2"`
	Y2          float64 `json:"boundingBoxY2"`
	Person      *struct {
		ID string `json:"id"`
	} `json:"person"`
}

func (f iFace) box() (x1, y1, x2, y2 float64, ok bool) {
	if f.ImageWidth <= 0 || f.ImageHeight <= 0 {
		return 0, 0, 0, 0, false
	}
	return f.X1 / f.ImageWidth, f.Y1 / f.ImageHeight, f.X2 / f.ImageWidth, f.Y2 / f.ImageHeight, true
}

// iou is how much two boxes overlap: 0 none, 1 the same.
func iou(ax1, ay1, ax2, ay2, bx1, by1, bx2, by2 float64) float64 {
	ix := math.Max(0, math.Min(ax2, bx2)-math.Max(ax1, bx1))
	iy := math.Max(0, math.Min(ay2, by2)-math.Max(ay1, by1))
	inter := ix * iy
	union := (ax2-ax1)*(ay2-ay1) + (bx2-bx1)*(by2-by1) - inter
	if union <= 0 {
		return 0
	}
	return inter / union
}

// matchIoU is how much a moved face box must overlap a face Immich found to be that face.
const matchIoU = 0.3

// faceScale is the picture size boxes are given in when a face is added by hand (Immich keeps ratios).
const faceScale = 10000

// MatchPeople puts each moved person on the faces Immich found where their
// boxes were: the person Immich already made of most of those faces is
// renamed (or a new one is made), the matched faces go to them, and a box
// Immich found no face at is added by hand and listed.
func (l *Lib) MatchPeople(ctx context.Context, people []library.FaceMatch) ([]string, error) {
	var problems []string
	faces := map[string][]iFace{} // Immich asset ID → its faces
	facesOf := func(aid string) ([]iFace, error) {
		if f, ok := faces[aid]; ok {
			return f, nil
		}
		var f []iFace
		if err := l.call(ctx, http.MethodGet, "/faces?id="+url.QueryEscape(aid), nil, &f, "read the faces", true); err != nil && !isNotFound(err) {
			return nil, err
		}
		faces[aid] = f
		return f, nil
	}
	used := map[string]bool{}    // Immich face IDs given to a moved person
	claimed := map[string]bool{} // Immich people a moved person became
	// the people with the most faces choose first
	sort.SliceStable(people, func(i, j int) bool { return countFaces(people[i]) > countFaces(people[j]) })
	for _, p := range people {
		type hit struct{ face, person string }
		var hits []hit
		type miss struct {
			aid string
			f   library.ExportFace
		}
		var misses []miss
		votes := map[string]int{}
		assets := make([]string, 0, len(p.Faces))
		for aid := range p.Faces {
			assets = append(assets, aid)
		}
		sort.Strings(assets)
		for _, pub := range assets {
			aid := l.src(library.KindAsset, pub)
			found, err := facesOf(aid)
			if err != nil {
				return problems, err
			}
			for _, b := range p.Faces[pub] {
				best, bestScore := -1, matchIoU
				for i, f := range found {
					if used[f.ID] {
						continue
					}
					x1, y1, x2, y2, ok := f.box()
					if !ok {
						continue
					}
					if s := iou(b.X1, b.Y1, b.X2, b.Y2, x1, y1, x2, y2); s >= bestScore {
						best, bestScore = i, s
					}
				}
				if best < 0 {
					misses = append(misses, miss{aid, b})
					continue
				}
				f := found[best]
				used[f.ID] = true
				owner := ""
				if f.Person != nil {
					owner = f.Person.ID
					votes[owner]++
				}
				hits = append(hits, hit{f.ID, owner})
			}
		}
		// who they are in Immich: from an earlier run, else the person Immich made of most of their faces, else new
		target := ""
		if sid := l.src(library.KindPerson, p.Person.ID); !claimed[sid] && l.personExists(ctx, sid) {
			target = sid
		}
		if target == "" {
			best := 0
			for id, n := range votes {
				if !claimed[id] && (n > best || n == best && id < target) {
					target, best = id, n
				}
			}
		}
		body := map[string]any{"isHidden": p.Person.Hidden}
		if name := strings.TrimSpace(p.Person.Name); name != "" {
			body["name"] = name
		}
		if p.Person.BirthDate != "" {
			body["birthDate"] = p.Person.BirthDate
		}
		if target == "" {
			if len(hits) == 0 && len(misses) == 0 {
				if p.Person.Name != "" {
					problems = append(problems, fmt.Sprintf("%s: no faces to put them on", p.Person.Name))
				}
				continue
			}
			var made iPerson
			if err := l.call(ctx, http.MethodPost, "/people", body, &made, "add the person", false); err != nil {
				return problems, err
			}
			target = made.ID
		} else if err := l.call(ctx, http.MethodPut, "/people/"+url.PathEscape(target), body, nil, "name the person", true); err != nil {
			return problems, err
		}
		claimed[target] = true
		if err := l.ids.Put(ctx, library.KindPerson, l.inst, p.Person.ID, target); err != nil {
			return problems, err
		}
		for _, h := range hits {
			if h.person == target {
				continue
			}
			if err := l.call(ctx, http.MethodPut, "/faces/"+url.PathEscape(h.face), map[string]any{"id": target}, nil, "put the face on the person", true); err != nil {
				return problems, err
			}
		}
		added := 0
		for _, m := range misses {
			b := m.f
			body := map[string]any{"personId": target, "assetId": m.aid, "imageWidth": faceScale, "imageHeight": faceScale,
				"x": int(math.Round(b.X1 * faceScale)), "y": int(math.Round(b.Y1 * faceScale)),
				"width": max(1, int(math.Round((b.X2-b.X1)*faceScale))), "height": max(1, int(math.Round((b.Y2-b.Y1)*faceScale)))}
			if err := l.call(ctx, http.MethodPost, "/faces", body, nil, "add the face", false); err != nil {
				problems = append(problems, fmt.Sprintf("%s: a face box on %s couldn't be added: %v", personLabel(p.Person), m.aid, err))
				continue
			}
			added++
		}
		if added > 0 {
			problems = append(problems, fmt.Sprintf("%s: Immich didn't find %d of their %d faces; those boxes were added by hand", personLabel(p.Person), added, countFaces(p)))
		}
	}
	return problems, nil
}

func (l *Lib) personExists(ctx context.Context, id string) bool {
	var p iPerson
	return l.call(ctx, http.MethodGet, "/people/"+url.PathEscape(id), nil, &p, "read the person", true) == nil && p.ID != ""
}

func countFaces(p library.FaceMatch) int {
	n := 0
	for _, f := range p.Faces {
		n += len(f)
	}
	return n
}

func personLabel(p library.Person) string {
	if p.Name != "" {
		return p.Name
	}
	return "an unnamed person (" + p.ID + ")"
}

func isNotFound(err error) bool {
	return errors.Is(err, library.ErrNotFound)
}
