package native

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/abjelosevic88/pocket-homelab-photos/internal/library"
	"golang.org/x/crypto/bcrypt"
)

// Shared links: an album (as it is whenever the link is opened) or chosen
// photos, open to anyone who has the link, until it expires or is revoked.
//
// The address is BASE/s/<key>. The key is the link's ID (16 bytes) and an
// HMAC-SHA256 of the ID and a nonce under a key derived from secret.key
// (16 bytes): 43 characters, 128 bits nobody can guess, and nothing in the
// database that opens a link by itself. Deleting the row revokes it at once.
// Every request checks the link again (expiry, revocation, the album still
// holding the photo, the photo not in the trash), so nothing outlives a link.

const (
	maxLinkLife    = 366 * 24 * time.Hour // a link always expires, at most a year on
	maxLinkPhotos  = 10000
	minLinkPass    = 8
	maxLinkPass    = 72 // bcrypt reads no more
	maxLinkLabel   = 200
	linkTokenBytes = 32
)

// Share is an open shared link (the public pages, internal/server/share.go).
type Share struct {
	ID, Kind, AlbumID, Label, AlbumName      string
	Owner                                    int64
	nonce, passHash                          string
	Expires                                  time.Time
	AllowDownload, AllowUpload, ShowMetadata bool
}

// Protected says whether the link needs its password.
func (sh *Share) Protected() bool { return sh.passHash != "" }

// Title is what the page is called.
func (sh *Share) Title() string {
	switch {
	case sh.Label != "":
		return sh.Label
	case sh.AlbumName != "":
		return sh.AlbumName
	}
	return "Shared photos"
}

// linkToken is the key in a link's address.
func (s *Service) linkToken(id, nonce string) string {
	raw, err := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
	if err != nil || len(raw) != 16 {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(append(raw, s.linkMAC(raw, nonce)...))
}

func (s *Service) linkMAC(id []byte, nonce string) []byte {
	m := hmac.New(sha256.New, s.linkKey)
	m.Write([]byte("pocket-photos shared link v1\x00"))
	m.Write(id)
	m.Write([]byte{0})
	m.Write([]byte(nonce))
	return m.Sum(nil)[:16]
}

func (s *Service) linkURL(id, nonce string) string {
	if s.shareURL == "" {
		return ""
	}
	return s.shareURL + "/s/" + s.linkToken(id, nonce)
}

// linksOn says why there are no shared links, or nil.
func (s *Service) linksOn() error {
	if len(s.linkKey) < 16 {
		return library.Errorf(library.ErrNotSupported, "Shared links need the server's secret key")
	}
	if s.shareURL == "" {
		return library.Errorf(library.ErrNotSupported, "Shared links need the address people open them at (BASE_URL, or SHARE_URL on the server)")
	}
	return nil
}

func (l *Lib) SharedLinks(ctx context.Context) ([]library.SharedLink, error) {
	rows, err := l.s.r.QueryContext(ctx, `SELECT k.id, k.nonce, k.kind, COALESCE(k.album_id,''), k.label, k.password_hash<>'', k.expires_at,
		k.allow_download, k.allow_upload, k.show_metadata, COALESCE(al.name,''), COALESCE(al.cover_id,'') FROM native_links k LEFT JOIN native_albums al ON al.id = k.album_id
		WHERE k.owner_id=? ORDER BY k.created_at DESC`, l.u.ID)
	if err != nil {
		return nil, err
	}
	out := []library.SharedLink{}
	for rows.Next() {
		var x library.SharedLink
		var nonce string
		if err := rows.Scan(&x.ID, &nonce, &x.Kind, &x.AlbumID, &x.Label, &x.Protected, &x.ExpiresAt, &x.AllowDownload, &x.AllowUpload, &x.ShowMetadata, &x.AlbumName, &x.CoverID); err != nil {
			rows.Close()
			return nil, err
		}
		x.URL = l.s.linkURL(x.ID, nonce)
		out = append(out, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Kind != "photos" {
			continue
		}
		ids, err := l.s.linkAssetIDs(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].IDs = ids
		if len(ids) > 0 {
			out[i].CoverID = ids[0]
		}
	}
	return out, nil
}

func (s *Service) linkAssetIDs(ctx context.Context, linkID string) ([]string, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT asset_id FROM native_link_assets WHERE link_id=? ORDER BY position`, linkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (l *Lib) CreateSharedLink(ctx context.Context, in library.SharedLinkInput) (*library.SharedLink, error) {
	if err := l.s.linksOn(); err != nil {
		return nil, err
	}
	now := l.s.now().UTC()
	exp, err := linkExpiry(in.ExpiresAt, now)
	if err != nil {
		return nil, err
	}
	label := strings.TrimSpace(in.Label)
	if utf8.RuneCountInString(label) > maxLinkLabel {
		return nil, library.Errorf(library.ErrInvalid, fmt.Sprintf("the label is longer than %d characters", maxLinkLabel))
	}
	var hash string
	if in.Password != "" {
		if len(in.Password) < minLinkPass || len(in.Password) > maxLinkPass {
			return nil, library.Errorf(library.ErrInvalid, fmt.Sprintf("a link's password has %d to %d characters", minLinkPass, maxLinkPass))
		}
		b, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
		if err != nil {
			return nil, err
		}
		hash = string(b)
	}
	var kind string
	var ids []string
	switch {
	case in.AlbumID != "" && len(in.IDs) > 0:
		return nil, library.Errorf(library.ErrInvalid, "share an album or photos, not both")
	case in.AlbumID != "":
		kind = "album"
		var owner int64
		err := l.s.qr(ctx, `SELECT owner_id FROM native_albums WHERE id=?`, in.AlbumID).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) || err == nil && owner != l.u.ID {
			// only the album's owner makes a link anyone can open
			return nil, library.Errorf(library.ErrNotFound, "only the album's owner can share it with a link")
		}
		if err != nil {
			return nil, err
		}
	case len(in.IDs) > 0:
		kind = "photos"
		if in.AllowUpload {
			return nil, library.Errorf(library.ErrInvalid, "only an album link can accept uploads")
		}
		if len(in.IDs) > maxLinkPhotos {
			return nil, library.Errorf(library.ErrInvalid, fmt.Sprintf("a link holds at most %d photos (share an album instead)", maxLinkPhotos))
		}
		seen := map[string]bool{}
		for _, id := range l.s.resolve(ctx, in.IDs) {
			if seen[id] {
				continue
			}
			seen[id] = true
			a, err := l.own(ctx, id)
			if err != nil {
				return nil, err
			}
			if a.TrashedAt.Valid || a.LiveOf.Valid || a.Locked {
				return nil, library.Errorf(library.ErrInvalid, "a trashed or locked photo can't be shared")
			}
			ids = append(ids, a.ID)
		}
	default:
		return nil, library.Errorf(library.ErrInvalid, "choose an album or photos to share")
	}
	id, nonce := NewID(), randomHex(16)
	tx, err := l.s.w.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var album any
	if kind == "album" {
		album = in.AlbumID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO native_links(id, owner_id, nonce, kind, album_id, label, password_hash, expires_at, allow_download, allow_upload, show_metadata, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, id, l.u.ID, nonce, kind, album, label, hash, exp.Format(time.RFC3339), in.AllowDownload, in.AllowUpload && kind == "album", in.ShowMetadata, l.s.stamp()); err != nil {
		return nil, err
	}
	for i, aid := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT INTO native_link_assets(link_id, asset_id, position) VALUES(?,?,?)`, id, aid, i); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	links, err := l.SharedLinks(ctx)
	if err != nil {
		return nil, err
	}
	for _, x := range links {
		if x.ID == id {
			return &x, nil
		}
	}
	return nil, library.ErrNotFound
}

// linkExpiry reads when a link should stop working: always set, in the
// future, at most a year on.
func linkExpiry(v string, now time.Time) (time.Time, error) {
	if v == "" {
		return time.Time{}, library.Errorf(library.ErrInvalid, "choose when the link expires (at most a year from now)")
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, library.Errorf(library.ErrInvalid, "the expiry is not a time (RFC 3339)")
	}
	t = t.UTC().Truncate(time.Second)
	if !t.After(now.Add(time.Minute)) {
		return time.Time{}, library.Errorf(library.ErrInvalid, "the expiry is in the past")
	}
	if t.After(now.Add(maxLinkLife)) {
		return time.Time{}, library.Errorf(library.ErrInvalid, "a link can last at most a year")
	}
	return t, nil
}

func (l *Lib) DeleteSharedLink(ctx context.Context, id string) error {
	res, err := l.s.w.ExecContext(ctx, `DELETE FROM native_links WHERE id=? AND owner_id=?`, id, l.u.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return library.ErrNotFound
	}
	return nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := randRead(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// ---- the public side: what a link opens ----

// OpenShare finds the link of a key. Anything wrong (malformed, forged,
// revoked, expired, no secret key) is ErrNotFound, the same for each.
func (s *Service) OpenShare(ctx context.Context, token string) (*Share, error) {
	if len(s.linkKey) < 16 || len(token) != 43 {
		return nil, library.ErrNotFound
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token) // one spelling per key
	if err != nil || len(raw) != linkTokenBytes {
		return nil, library.ErrNotFound
	}
	h := hex.EncodeToString(raw[:16])
	id := h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
	var sh Share
	var exp string
	err = s.qr(ctx, `SELECT k.id, k.kind, COALESCE(k.album_id,''), k.label, COALESCE(al.name,''), k.owner_id, k.nonce, k.password_hash, k.expires_at,
		k.allow_download, k.allow_upload, k.show_metadata FROM native_links k LEFT JOIN native_albums al ON al.id = k.album_id WHERE k.id=?`, id).
		Scan(&sh.ID, &sh.Kind, &sh.AlbumID, &sh.Label, &sh.AlbumName, &sh.Owner, &sh.nonce, &sh.passHash, &exp, &sh.AllowDownload, &sh.AllowUpload, &sh.ShowMetadata)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, library.ErrNotFound
		}
		return nil, err
	}
	if !hmac.Equal(raw[16:], s.linkMAC(raw[:16], sh.nonce)) {
		return nil, library.ErrNotFound
	}
	if sh.Expires, err = time.Parse(time.RFC3339, exp); err != nil || !s.now().Before(sh.Expires) {
		return nil, library.ErrNotFound
	}
	if sh.Kind == "album" && sh.AlbumID == "" { // its album is gone
		return nil, library.ErrNotFound
	}
	return &sh, nil
}

// CheckPassword says whether a password opens the link (bcrypt: slow on purpose).
func (s *Service) CheckPassword(sh *Share, password string) bool {
	if sh.passHash == "" {
		return true
	}
	return len(password) <= maxLinkPass && bcrypt.CompareHashAndPassword([]byte(sh.passHash), []byte(password)) == nil
}

// UnlockToken is what the browser keeps once the password was right: until
// when, and an HMAC that changes with the link's nonce and password.
func (s *Service) UnlockToken(sh *Share, until time.Time) string {
	exp := strconv.FormatInt(until.Unix(), 10)
	return exp + "." + base64.RawURLEncoding.EncodeToString(s.unlockMAC(sh, exp))
}

// Unlocked says whether the browser's token opens a password link.
func (s *Service) Unlocked(sh *Share, token string) bool {
	if sh.passHash == "" {
		return true
	}
	exp, mac, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	n, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || !s.now().Before(time.Unix(n, 0)) {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(mac)
	return err == nil && hmac.Equal(got, s.unlockMAC(sh, exp))
}

func (s *Service) unlockMAC(sh *Share, exp string) []byte {
	m := hmac.New(sha256.New, s.linkKey)
	m.Write([]byte("pocket-photos shared link unlock v1\x00" + sh.ID + "\x00" + sh.nonce + "\x00" + sh.passHash + "\x00" + exp))
	return m.Sum(nil)
}

// Opened counts a visit (at most once a minute is written).
func (s *Service) Opened(ctx context.Context, sh *Share) {
	now := s.now().UTC()
	if last, ok := linkOpened.Load(sh.ID); ok && now.Sub(last.(time.Time)) < time.Minute {
		return // the single writer isn't asked for every page
	}
	linkOpened.Store(sh.ID, now)
	_, _ = s.w.ExecContext(ctx, `UPDATE native_links SET opens=opens+1, opened_at=? WHERE id=? AND opened_at < ?`,
		now.Format(time.RFC3339), sh.ID, now.Add(-time.Minute).Format(time.RFC3339))
}

// shareFrom is the FROM and WHERE of the photos a link shows (args: the link's).
func shareFrom(sh *Share) (string, []any) {
	base := ` a.trashed_at IS NULL AND a.locked = 0 AND a.live_of IS NULL AND a.status<>'new'`
	// only the link owner's own photos, whatever else is in the album: a photo
	// someone else added, or one the owner may only look at, is never published
	base += ` AND a.owner_id=?`
	if sh.Kind == "album" {
		return ` FROM native_assets a JOIN native_album_assets x ON x.asset_id = a.id WHERE x.album_id=? AND` + base, []any{sh.AlbumID, sh.Owner}
	}
	return ` FROM native_assets a JOIN native_link_assets x ON x.asset_id = a.id WHERE x.link_id=? AND` + base, []any{sh.ID, sh.Owner}
}

// ShareUpload takes a guest's photo/video on an upload-enabled album link,
// ingests it into the link owner's library, and adds it to the album.
func (s *Service) ShareUpload(ctx context.Context, sh *Share, name string, body io.Reader) (*library.Uploaded, error) {
	if !sh.AllowUpload || sh.Kind != "album" || sh.AlbumID == "" {
		return nil, library.ErrNotFound
	}
	up, err := s.Ingest(ctx, sh.Owner, library.Upload{Name: name, Body: body})
	if err != nil {
		return nil, err
	}
	now := s.stamp()
	if _, err := s.w.ExecContext(ctx, `INSERT OR IGNORE INTO native_album_assets(album_id, asset_id, added_by, added_at) VALUES(?,?,?,?)`,
		sh.AlbumID, up.ID, sh.Owner, now); err != nil {
		return nil, err
	}
	_, _ = s.w.ExecContext(ctx, `UPDATE native_albums SET updated_at=? WHERE id=?`, now, sh.AlbumID)
	return up, nil
}

// ShareAssets is a page of the link's photos (oldest first for an album, as chosen for photos) and how many there are.
func (s *Service) ShareAssets(ctx context.Context, sh *Share, offset, limit int) ([]library.Asset, int, error) {
	from, args := shareFrom(sh)
	var total int
	if err := s.qr(ctx, `SELECT COUNT(1)`+from, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := ` ORDER BY a.sort_at, a.id`
	if sh.Kind == "photos" {
		order = ` ORDER BY x.position`
	}
	rows, err := s.r.QueryContext(ctx, `SELECT `+rowCols+from+order+` LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []library.Asset{}
	for rows.Next() {
		a, err := scanRow(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, sh.public(a))
	}
	return out, total, rows.Err()
}

// public is what a link shows of a photo: no place, camera or file name
// unless the owner chose to show details.
func (sh *Share) public(a *row) library.Asset {
	x := a.toAsset(sh.ShowMetadata, nil)
	if !sh.ShowMetadata {
		x.Name, x.Description, x.Taken, x.TakenAt, x.AddedAt, x.Mime, x.Size = "", "", "", "", "", "", 0
		x.Rating, x.Favorite, x.Archived = 0, false, false
	}
	x.LiveVideoID, x.StackID = "", ""
	return x
}

// shareRow is a photo of the link (else ErrNotFound).
func (s *Service) shareRow(ctx context.Context, sh *Share, id string) (*row, error) {
	from, args := shareFrom(sh)
	a, err := scanRow(s.r.QueryRowContext(ctx, `SELECT `+rowCols+from+` AND a.id=?`, append(args, strings.ToLower(id))...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, library.ErrNotFound
	}
	return a, err
}

// ShareAsset is one photo of the link, and the ones before and after it.
func (s *Service) ShareAsset(ctx context.Context, sh *Share, id string) (cur library.Asset, prev, next string, err error) {
	a, err := s.shareRow(ctx, sh, id)
	if err != nil {
		return cur, "", "", err
	}
	from, args := shareFrom(sh)
	if sh.Kind == "photos" {
		var pos int
		if err := s.qr(ctx, `SELECT position FROM native_link_assets WHERE link_id=? AND asset_id=?`, sh.ID, a.ID).Scan(&pos); err != nil {
			return cur, "", "", err
		}
		_ = s.qr(ctx, `SELECT a.id`+from+` AND x.position<? ORDER BY x.position DESC LIMIT 1`, append(args, pos)...).Scan(&prev)
		_ = s.qr(ctx, `SELECT a.id`+from+` AND x.position>? ORDER BY x.position LIMIT 1`, append(args, pos)...).Scan(&next)
	} else {
		_ = s.qr(ctx, `SELECT a.id`+from+` AND (a.sort_at<? OR a.sort_at=? AND a.id<?) ORDER BY a.sort_at DESC, a.id DESC LIMIT 1`, append(args, a.SortAt, a.SortAt, a.ID)...).Scan(&prev)
		_ = s.qr(ctx, `SELECT a.id`+from+` AND (a.sort_at>? OR a.sort_at=? AND a.id>?) ORDER BY a.sort_at, a.id LIMIT 1`, append(args, a.SortAt, a.SortAt, a.ID)...).Scan(&next)
	}
	return sh.public(a), prev, next, nil
}

// ShareMedia is a picture or video of a photo of the link (edits applied).
// Originals only when the link allows downloads; a video without details is
// a copy with its metadata (its place, its camera) taken out.
func (s *Service) ShareMedia(ctx context.Context, sh *Share, id string, kind library.MediaKind) (*library.Media, error) {
	a, err := s.shareRow(ctx, sh, id)
	if err != nil {
		return nil, err
	}
	switch kind {
	case library.MediaThumbnail, library.MediaPreview:
		return s.media(ctx, a, kind, true)
	case library.MediaOriginal:
		if !sh.AllowDownload {
			return nil, library.ErrNotFound
		}
		m, err := s.media(ctx, a, kind, false)
		if err == nil && !sh.ShowMetadata { // the file's own name can tell where or who
			m.Header.Set("Content-Disposition", `attachment; filename="`+sh.publicName(a, 0)+`"`)
		}
		return m, err
	case library.MediaVideo:
		if a.Kind != "video" {
			return nil, library.ErrNotFound
		}
		if sh.ShowMetadata {
			return s.media(ctx, a, kind, false)
		}
		rel, err := s.bareVideo(ctx, a)
		if err != nil {
			return nil, err
		}
		return s.openMedia(rel, "video/mp4", "", kind)
	}
	return nil, library.ErrNotFound
}

// ShareDownload is a ZIP of the link's originals (when it allows downloads).
func (s *Service) ShareDownload(ctx context.Context, sh *Share) (*library.Media, error) {
	if !sh.AllowDownload {
		return nil, library.ErrNotFound
	}
	from, args := shareFrom(sh)
	rows, err := s.r.QueryContext(ctx, `SELECT `+rowCols+from+` ORDER BY a.sort_at, a.id LIMIT ?`, append(args, maxLinkPhotos)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []*row
	for rows.Next() {
		a, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	names := make([]string, len(list))
	for i, a := range list {
		names[i] = sh.publicName(a, i+1)
	}
	return s.zipNamed(list, names), nil
}

// publicName is a file's name on a link: its own with details shown, else
// photo-0001.jpg (n=0: photo.jpg).
func (sh *Share) publicName(a *row, n int) string {
	if sh.ShowMetadata {
		return a.Name
	}
	ext := strings.ToLower(filepath.Ext(a.Name))
	if len(ext) > 6 || strings.ContainsAny(ext, `"\/`) {
		ext = ""
	}
	base := "photo"
	if a.Kind == "video" {
		base = "video"
	}
	if n == 0 {
		return base + ext
	}
	return fmt.Sprintf("%s-%04d%s", base, n, ext)
}

// bareVideo is the playable copy of a video with its metadata taken out (its
// place above all), made once when a link without details first plays it.
func (s *Service) bareVideo(ctx context.Context, a *row) (string, error) {
	rel := sharedVideoPath(a.Owner, a.ID)
	if _, err := os.Stat(s.abs(rel)); err == nil {
		return rel, nil
	}
	if s.tools.ffmpeg == "" {
		return "", library.Errorf(library.ErrUnavailable, "this video can't be shown without its details (no ffmpeg)")
	}
	src := a.Path
	if a.Encoded != "" {
		src = a.Encoded
	}
	unlock := assetLock(a.ID) // one copy per video, however many play it at once
	defer unlock()
	if _, err := os.Stat(s.abs(rel)); err == nil {
		return rel, nil
	}
	if failedRecently(a.ID + "/shared") {
		return "", library.Errorf(library.ErrUnavailable, "this video can't be shown without its details right now")
	}
	select { // anonymous visitors get one slot of their own, never the app's
	case publicRenders <- struct{}{}:
		defer func() { <-publicRenders }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	dst := s.abs(rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return "", err
	}
	tmp := dst + ".part-" + randomHex(6) + ".mp4"
	defer os.Remove(tmp)
	// the streams as they are, every tag and chapter left out, the index first
	if _, err := run(ctx, time.Hour, s.tools.ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-i", s.abs(src),
		"-map", "0:v:0", "-map", "0:a:0?", "-c", "copy", "-map_metadata", "-1", "-map_metadata:s", "-1", "-map_chapters", "-1",
		"-fflags", "+bitexact", "-flags:v", "+bitexact", "-flags:a", "+bitexact", "-movflags", "+faststart", "-f", "mp4", tmp); err != nil {
		rememberFailure(a.ID + "/shared")
		return "", library.Errorf(library.ErrUnavailable, "this video can't be shown without its details: "+err.Error())
	}
	return rel, os.Rename(tmp, dst)
}

// sharedVideoPath is a video's copy without metadata (bareVideo).
func sharedVideoPath(owner int64, id string) string {
	return fmt.Sprintf("thumbs/%d/%s/%s-shared.mp4", owner, id[:2], id)
}

var randRead = rand.Read

var (
	linkOpened    sync.Map                 // link ID → when its visit was last written
	publicRenders = make(chan struct{}, 1) // renders anonymous visitors start (bareVideo)
	assetLocks    sync.Map                 // asset ID → *sync.Mutex: one render of an asset at a time
	failures      sync.Map                 // what → when it last failed: not tried again for a while
)

// assetLock holds one asset's lock; the returned func lets go.
func assetLock(id string) func() {
	v, _ := assetLocks.LoadOrStore(id, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

const retryAfterFailure = 10 * time.Minute

func rememberFailure(what string) { failures.Store(what, time.Now()) }

func failedRecently(what string) bool {
	v, ok := failures.Load(what)
	if !ok {
		return false
	}
	if time.Since(v.(time.Time)) > retryAfterFailure {
		failures.Delete(what)
		return false
	}
	return true
}
