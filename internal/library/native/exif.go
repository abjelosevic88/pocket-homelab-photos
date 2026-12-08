package native

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// exifTool is one long-running exiftool (-stay_open), so reading the
// metadata of 18,000 files doesn't start Perl 18,000 times. Calls take turns.
type exifTool struct {
	bin string
	tz  *time.Location

	mu    sync.Mutex
	cmd   *exec.Cmd
	in    io.WriteCloser
	out   *bufio.Reader
	calls int
}

func newExifTool(bin string, tz *time.Location) *exifTool { return &exifTool{bin: bin, tz: tz} }

// exifTags are what the metadata job asks exiftool for.
var exifTags = []string{"-DateTimeOriginal", "-SubSecDateTimeOriginal", "-OffsetTimeOriginal", "-OffsetTime", "-CreateDate", "-CreationDate",
	"-ModifyDate", "-GPSLatitude", "-GPSLongitude", "-Make", "-Model", "-LensModel", "-FNumber", "-ExposureTime", "-ISO", "-FocalLength",
	"-ImageWidth", "-ImageHeight", "-ExifImageWidth", "-ExifImageHeight", "-Orientation", "-Rotation", "-Duration", "-ContentIdentifier",
	"-MotionPhoto", "-MicroVideo", "-MicroVideoOffset", "-DirectoryItemSemantic", "-DirectoryItemMime", "-DirectoryItemLength", "-DirectoryItemPadding", "-ImageDescription", "-Description", "-Caption-Abstract", "-Rating",
	"-MIMEType", "-CompressorID", "-VideoCodec"}

// exifData is exiftool's answer for one file (-n: numbers as numbers).
type exifData map[string]any

func (e exifData) str(keys ...string) string {
	for _, k := range keys {
		switch v := e[k].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
	}
	return ""
}

func (e exifData) num(keys ...string) (float64, bool) {
	for _, k := range keys {
		switch v := e[k].(type) {
		case float64:
			return v, true
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

// list is a tag exiftool gives as a list (one value or several).
func (e exifData) list(key string) []string {
	var out []string
	add := func(v any) {
		switch v := v.(type) {
		case string:
			out = append(out, strings.TrimSpace(v))
		case float64:
			out = append(out, strconv.FormatFloat(v, 'f', -1, 64))
		}
	}
	switch v := e[key].(type) {
	case []any:
		for _, x := range v {
			add(x)
		}
	case nil:
	default:
		add(v)
	}
	return out
}

// Read asks exiftool about one file.
func (x *exifTool) Read(ctx context.Context, file string) (exifData, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.cmd == nil || x.calls > 2000 { // a fresh one now and then: exiftool grows
		x.stop()
		if err := x.start(); err != nil {
			return nil, err
		}
	}
	x.calls++
	args := append([]string{"-json", "-n", "-api", "QuickTimeUTC=1", "-api", "LargeFileSupport=1"}, exifTags...)
	args = append(args, file, "-execute") // (no "--": in an argument file it would make "-execute" a file name)
	if _, err := io.WriteString(x.in, strings.Join(args, "\n")+"\n"); err != nil {
		x.stop()
		return nil, err
	}
	type result struct {
		b   []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		var buf strings.Builder
		for {
			line, err := x.out.ReadString('\n')
			if err != nil {
				done <- result{nil, err}
				return
			}
			if strings.TrimSpace(line) == "{ready}" {
				done <- result{[]byte(buf.String()), nil}
				return
			}
			buf.WriteString(line)
		}
	}()
	var res result
	select {
	case res = <-done:
	case <-ctx.Done():
		x.stop()
		return nil, ctx.Err()
	case <-time.After(60 * time.Second):
		x.stop()
		return nil, errors.New("exiftool took too long")
	}
	if res.err != nil {
		x.stop()
		return nil, res.err
	}
	var out []exifData
	if err := json.Unmarshal(res.b, &out); err != nil || len(out) == 0 {
		return nil, fmt.Errorf("exiftool: no answer for the file")
	}
	return out[0], nil
}

func (x *exifTool) start() error {
	cmd := exec.Command(x.bin, "-stay_open", "True", "-@", "-")
	cmd.Env = append(os.Environ(), "TZ="+x.tz.String())
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return err
	}
	x.cmd, x.in, x.out, x.calls = cmd, in, bufio.NewReaderSize(out, 1<<16), 0
	return nil
}

func (x *exifTool) stop() {
	if x.cmd == nil {
		return
	}
	_, _ = io.WriteString(x.in, "-stay_open\nFalse\n")
	_ = x.in.Close()
	done := make(chan struct{})
	go func() { _ = x.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = x.cmd.Process.Kill()
		<-done
	}
	x.cmd = nil
}

// Close stops exiftool.
func (x *exifTool) Close() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.stop()
}

// exifClock reads an exiftool date ("2024:06:14 18:20:00", optionally
// ".123" and "+02:00" or "Z"): the clock time and, when it has a zone, the moment.
func exifClock(s string) (clock time.Time, zone *time.Location, ok bool) {
	s = strings.TrimSpace(s)
	if len(s) < 19 || strings.HasPrefix(s, "0000") {
		return time.Time{}, nil, false
	}
	base := s[:19]
	rest := s[19:]
	if strings.HasPrefix(rest, ".") {
		i := 1
		for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
			i++
		}
		rest = rest[i:]
	}
	t, err := time.Parse("2006:01:02 15:04:05", base)
	if err != nil {
		if t, err = time.Parse("2006-01-02 15:04:05", base); err != nil {
			return time.Time{}, nil, false
		}
	}
	if t.Year() < 1900 {
		return time.Time{}, nil, false
	}
	return t, zoneOf(rest), true
}

// zoneOf reads "+02:00", "-0500" or "Z".
func zoneOf(s string) *time.Location {
	s = strings.TrimSpace(s)
	if s == "Z" {
		return time.UTC
	}
	s = strings.ReplaceAll(s, ":", "")
	if len(s) != 5 || (s[0] != '+' && s[0] != '-') {
		return nil
	}
	hh, e1 := strconv.Atoi(s[1:3])
	mm, e2 := strconv.Atoi(s[3:5])
	if e1 != nil || e2 != nil || hh > 14 || mm > 59 {
		return nil
	}
	sec := hh*3600 + mm*60
	if s[0] == '-' {
		sec = -sec
	}
	return time.FixedZone(s[:3]+":"+s[3:], sec)
}
