// Package mlclient talks to the ML add-on (ml/server.py, the "ml" compose
// profile): picture and text vectors for smart search, faces and their
// vectors, and text read from photos. The add-on keeps nothing; the Pocket
// library stores what it answers.
package mlclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The add-on's features (each loaded, and switched on, on its own).
const (
	Embed         = "embed" // smart search
	Faces         = "faces"
	FacesBuffaloL = "faces_buffalo_l" // high-accuracy face model (buffalo_l, loaded on demand)
	OCR           = "ocr"
	Multilingual  = "multilingual" // words in other languages for smart search (loaded when first asked for)
)

// Face recognition models.
const (
	FaceModelSFace    = "sface"     // YuNet + SFace (37 MB, fast)
	FaceModelBuffaloL = "buffalo_l" // SCRFD-10G + ArcFace w600k_r50 (182 MB, high accuracy)
)

// Languages smart search reads words in.
const (
	English     = "english"
	AnyLanguage = "multilingual"
)

// ErrUnavailable is the add-on not answering, or the feature not loaded there:
// the work waits, nothing is counted as failed.
var ErrUnavailable = errors.New("the ML add-on isn't answering")

// ErrLoading is a model being fetched or loaded for its first use: this one
// request can't be answered yet, the add-on itself is fine.
var ErrLoading = errors.New("the ML add-on is loading that model")

// Client is the add-on at one address.
type Client struct {
	URL   string
	Token string
	HTTP  *http.Client
}

// New is a client for an address ("http://pocket-photos-ml:3003").
func New(addr, token string) *Client {
	return &Client{URL: strings.TrimRight(addr, "/"), Token: token, HTTP: &http.Client{Timeout: 2 * time.Minute}}
}

// FeatureState is one feature in /health.
type FeatureState struct {
	State  string `json:"state"` // off | loading | ready | failed
	Model  string `json:"model"`
	Loaded bool   `json:"loaded"`           // in memory now (it is let go when unused for a while)
	Device string `json:"device,omitempty"` // cpu | gpu
	Error  string `json:"error,omitempty"`
}

// Health is what the add-on has loaded.
type Health struct {
	Version  string                  `json:"version"`
	Device   string                  `json:"device,omitempty"`    // what it was told: auto | cpu | gpu
	ModelTTL float64                 `json:"model_ttl,omitempty"` // seconds unused before a model is let go
	Features map[string]FeatureState `json:"features"`
}

// Ready gives a feature's model when it can be used.
func (h *Health) Ready(feature string) (model string, ok bool) {
	if h == nil {
		return "", false
	}
	f, ok := h.Features[feature]
	if !ok || f.State != "ready" {
		return "", false
	}
	return f.Model, true
}

// Box is a face's place in fractions of the picture: x1, y1, x2, y2.
type Box [4]float64

// Face is a face the add-on read: its box, a unit vector, how sure it was.
type Face struct {
	Box       Box       `json:"box"`
	Score     float64   `json:"score"`
	Embedding []float32 `json:"embedding"`
	Aligned   bool      `json:"aligned"` // a given box found again (by eyes, nose, mouth) before it was read
}

// FacesResult is /faces: Given in the order of the boxes asked about (an
// empty Embedding when a box couldn't be read), Found every face it sees.
type FacesResult struct {
	Model string `json:"model"`
	Given []Face `json:"given"`
	Found []Face `json:"found"`
}

// OCRResult is the text read from a picture, one line per line.
type OCRResult struct {
	Model string `json:"model"`
	Text  string `json:"text"`
}

func (c *Client) do(ctx context.Context, method, path, ctype string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// not reachable, refused, cut off, timed out: the add-on is down for now
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if res.StatusCode == http.StatusServiceUnavailable && code(b) == "loading" {
		return fmt.Errorf("%w: %s", ErrLoading, msg(b, res.Status))
	}
	if res.StatusCode == http.StatusServiceUnavailable || res.StatusCode == http.StatusBadGateway || res.StatusCode == http.StatusGatewayTimeout {
		return fmt.Errorf("%w: %s", ErrUnavailable, msg(b, res.Status))
	}
	if res.StatusCode >= 300 {
		return fmt.Errorf("ML add-on: %s", msg(b, res.Status))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("ML add-on: unexpected answer: %w", err)
	}
	return nil
}

func code(b []byte) string {
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(b, &e)
	return e.Code
}

func msg(b []byte, status string) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		return e.Error
	}
	return status
}

// Health asks what is loaded (a short wait: it is asked often).
func (c *Client) Health(ctx context.Context) (*Health, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var h Health
	if err := c.do(ctx, http.MethodGet, "/health", "", nil, &h); err != nil {
		if !errors.Is(err, ErrUnavailable) {
			err = fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		return nil, err
	}
	return &h, nil
}

type vector struct {
	Model     string    `json:"model"`
	Embedding []float32 `json:"embedding"`
}

// EmbedImage is a picture's vector for smart search.
func (c *Client) EmbedImage(ctx context.Context, jpeg []byte) ([]float32, string, error) {
	var v vector
	err := c.do(ctx, http.MethodPost, "/embed", "image/jpeg", jpeg, &v)
	return v.Embedding, v.Model, err
}

// EmbedText is the vector of words, to compare with pictures' vectors. The
// language is English or AnyLanguage (a second model, loaded when first asked
// for: ErrLoading until it is there).
func (c *Client) EmbedText(ctx context.Context, text, language string) ([]float32, string, error) {
	b, _ := json.Marshal(map[string]string{"text": text, "language": language})
	var v vector
	err := c.do(ctx, http.MethodPost, "/embed", "application/json", b, &v)
	return v.Embedding, v.Model, err
}

// Faces reads the faces on a picture: the boxes given (faces already known)
// and every face it finds. Optional model selects "sface" or "buffalo_l".
func (c *Client) Faces(ctx context.Context, jpeg []byte, boxes []Box, model ...string) (*FacesResult, error) {
	q := url.Values{}
	if len(model) > 0 && model[0] != "" {
		q.Set("model", model[0])
	}
	if len(boxes) > 0 {
		parts := make([]string, 0, len(boxes))
		for _, b := range boxes {
			f := func(v float64) string { return strconv.FormatFloat(max(0, min(1, v)), 'f', 5, 64) }
			parts = append(parts, f(b[0])+","+f(b[1])+","+f(b[2])+","+f(b[3]))
		}
		q.Set("boxes", strings.Join(parts, ";"))
	}
	p := "/faces"
	if enc := q.Encode(); enc != "" {
		p += "?" + enc
	}
	var r FacesResult
	if err := c.do(ctx, http.MethodPost, p, "image/jpeg", jpeg, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// OCR reads the text in a picture.
func (c *Client) OCR(ctx context.Context, jpeg []byte) (*OCRResult, error) {
	var r OCRResult
	if err := c.do(ctx, http.MethodPost, "/ocr", "image/jpeg", jpeg, &r); err != nil {
		return nil, err
	}
	return &r, nil
}
