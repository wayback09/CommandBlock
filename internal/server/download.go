package server

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dev.servebuilder.app/internal/applog"
	"dev.servebuilder.app/internal/netx"
)

func HTTPClient() *http.Client {
	return netx.Client(0)
}

type Progress struct {
	Stage   string
	Message string
	Done    int64
	Total   int64
	Path    string
}

func (p Progress) Fraction() float64 {
	if p.Total <= 0 {
		return -1
	}
	return float64(p.Done) / float64(p.Total)
}

func newRequest(ctx context.Context, urlStr string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "CommandBlock/0.1.0 (desktop app)")
	return req, nil
}

// downloadIdleTimeout is how long a download may receive nothing before it reconnects.
const downloadIdleTimeout = 30 * time.Second

// downloadRetryDelay is the wait before the first reconnect.
var downloadRetryDelay = time.Second

var errDownloadStalled = errors.New("the download stopped receiving data")

// partial is a download in progress. It survives dropped connections, and with a
// known checksum also failed builds and restarts of the app.
type partial struct {
	path  string
	etag  string // proves the server still has the same file
	total int64
}

func (p *partial) size() int64 {
	info, err := os.Stat(p.path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// DownloadFile fetches urlStr to dest and checks its hash. When the connection
// drops it continues from where it stopped, for as long as it keeps moving forward.
func DownloadFile(ctx context.Context, client *http.Client, urlStr, dest, wantSHA256, wantSHA512 string, emit func(Progress)) error {
	if client == nil {
		client = HTTPClient()
	}
	if emit == nil {
		emit = func(Progress) {}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	verified := wantSHA256 != "" || wantSHA512 != ""
	id := sha256.Sum256([]byte(urlStr + "|" + wantSHA256 + wantSHA512))
	part := &partial{path: filepath.Join(filepath.Dir(dest), ".sbdl-"+hex.EncodeToString(id[:8])+".part")}
	if !verified {
		_ = os.Remove(part.path) // nothing would prove that an old partial file is still right
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(part.path)
		}
	}()

	name := filepath.Base(dest)
	resumed := part.size() > 0
	const maxIdleTries = 6
	for idle := 0; ; {
		before := part.size()
		err := downloadPart(ctx, client, urlStr, part, verified, name, dest, emit)
		if err == nil {
			err = checkHashes(part.path, name, wantSHA256, wantSHA512)
			if err == nil {
				break
			}
			if !resumed {
				return err
			}
			// Pieces from several connections did not add up; fetch it once in one go.
			applog.Error("download", "resumed file is damaged, starting over", "file", name, "error", err)
			resumed = false
			_ = os.Remove(part.path)
			continue
		}
		have := part.size()
		if ctx.Err() != nil || !(errors.Is(err, errDownloadStalled) || netx.IsTransient(err)) {
			keep = verified && have > 0 && ctx.Err() != nil
			return err
		}
		if have > before {
			idle = 0
		} else {
			idle++
		}
		applog.Error("download", "connection dropped", "file", name, "have", have, "total", part.total, "error", err)
		if idle >= maxIdleTries {
			keep = verified && have > 0
			return fmt.Errorf("your internet connection keeps dropping while downloading %s (got %s). Try again and it will continue from there: %w", name, sizeText(have, part.total), err)
		}
		resumed = resumed || have > 0
		emit(Progress{Stage: "download", Message: name + ": connection dropped at " + sizeText(have, part.total) + ", continuing", Path: dest})
		if werr := netx.Wait(ctx, time.Duration(idle+1)*downloadRetryDelay); werr != nil {
			keep = verified && have > 0
			return werr
		}
	}
	if err := os.Chmod(part.path, 0o644); err != nil {
		return err
	}
	return os.Rename(part.path, dest)
}

// downloadPart appends to the partial file until the download ends or the connection drops.
func downloadPart(parent context.Context, client *http.Client, urlStr string, part *partial, verified bool, name, dest string, emit func(Progress)) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	req, err := newRequest(ctx, urlStr)
	if err != nil {
		return err
	}
	have := part.size()
	if have > 0 && (verified || part.etag != "") {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		if part.etag != "" {
			req.Header.Set("If-Range", part.etag)
		}
	}
	resp, err := netx.Get(client, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	switch {
	case resp.StatusCode == http.StatusPartialContent && strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", have)):
		flags |= os.O_APPEND
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && have > 0:
		if resp.Header.Get("Content-Range") == fmt.Sprintf("bytes */%d", have) {
			return nil // it was already complete
		}
		_ = os.Remove(part.path)
		return errDownloadStalled
	case resp.StatusCode == http.StatusPartialContent || resp.StatusCode < 200 || resp.StatusCode >= 300:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("download %s: HTTP %d: %s", urlStr, resp.StatusCode, strings.TrimSpace(string(body)))
	default:
		have = 0 // the server sent the whole file
		flags |= os.O_TRUNC
	}
	part.total = -1
	if resp.ContentLength >= 0 {
		part.total = have + resp.ContentLength
	}
	if etag := resp.Header.Get("ETag"); !strings.HasPrefix(etag, "W/") {
		part.etag = etag
	}
	f, err := os.OpenFile(part.path, flags, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	report := func() {
		emit(Progress{Stage: "download", Message: name + ": " + sizeText(have, part.total), Path: dest, Done: have, Total: part.total})
	}
	idle := time.AfterFunc(downloadIdleTimeout, func() { cancel(errDownloadStalled) })
	defer idle.Stop()
	buf := make([]byte, 32*1024)
	lastEmit := time.Now()
	for {
		n, rerr := resp.Body.Read(buf)
		idle.Reset(downloadIdleTimeout)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			have += int64(n)
			if time.Since(lastEmit) > 300*time.Millisecond {
				lastEmit = time.Now()
				report()
			}
		}
		if rerr == io.EOF {
			report()
			return f.Close()
		}
		if rerr != nil {
			if cause := context.Cause(ctx); cause != nil {
				return cause
			}
			return rerr
		}
	}
}

func checkHashes(p, name, wantSHA256, wantSHA512 string) error {
	for _, c := range []struct {
		kind, want string
		h          hash.Hash
	}{{"sha256", wantSHA256, sha256.New()}, {"sha512", wantSHA512, sha512.New()}} {
		if c.want == "" {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		_, err = io.Copy(c.h, f)
		f.Close()
		if err != nil {
			return err
		}
		if got := hex.EncodeToString(c.h.Sum(nil)); !strings.EqualFold(got, c.want) {
			return fmt.Errorf("checksum mismatch for %s: got %s %s, want %s", name, c.kind, got, c.want)
		}
	}
	return nil
}

// sizeText reads "23 of 52 MB", or "23 MB" when the total is unknown.
func sizeText(done, total int64) string {
	if total <= 0 {
		return fmt.Sprintf("%d MB", done>>20)
	}
	if total < 1<<20 {
		return fmt.Sprintf("%d of %d KB", done>>10, total>>10)
	}
	return fmt.Sprintf("%d of %d MB", done>>20, total>>20)
}

func GetJSON(ctx context.Context, client *http.Client, urlStr string, dst any) error {
	if client == nil {
		client = netx.Client(30 * time.Second)
	}
	req, err := newRequest(ctx, urlStr)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := netx.Get(client, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("GET %s: HTTP %d: %s", urlStr, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(dst)
	if errors.Is(err, io.EOF) {
		return errors.New("empty response")
	}
	return err
}
