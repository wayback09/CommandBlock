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
)

func HTTPClient() *http.Client {
	return &http.Client{Timeout: 0}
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

func DownloadFile(ctx context.Context, client *http.Client, urlStr, dest, wantSHA256, wantSHA512 string, emit func(Progress)) error {
	if client == nil {
		client = HTTPClient()
	}
	req, err := newRequest(ctx, urlStr)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("download %s: HTTP %d: %s", urlStr, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".sbdl-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()
	var hashes []hash.Hash
	var sha256H, sha512H hash.Hash
	if wantSHA256 != "" {
		sha256H = sha256.New()
		hashes = append(hashes, sha256H)
	}
	if wantSHA512 != "" {
		sha512H = sha512.New()
		hashes = append(hashes, sha512H)
	}
	writers := []io.Writer{tmp}
	for _, h := range hashes {
		writers = append(writers, h)
	}
	w := io.MultiWriter(writers...)
	total := resp.ContentLength
	var done int64
	buf := make([]byte, 32*1024)
	lastEmit := time.Now()
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			if emit != nil && (time.Since(lastEmit) > 150*time.Millisecond || done == total) {
				lastEmit = time.Now()
				emit(Progress{Stage: "download", Message: filepath.Base(dest), Path: dest, Done: done, Total: total})
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if emit != nil {
		emit(Progress{Stage: "download", Message: filepath.Base(dest), Path: dest, Done: done, Total: total})
	}
	if wantSHA256 != "" {
		got := hex.EncodeToString(sha256H.Sum(nil))
		if !strings.EqualFold(got, wantSHA256) {
			return fmt.Errorf("checksum mismatch for %s: got sha256 %s, want %s", filepath.Base(dest), got, wantSHA256)
		}
	}
	if wantSHA512 != "" {
		got := hex.EncodeToString(sha512H.Sum(nil))
		if !strings.EqualFold(got, wantSHA512) {
			return fmt.Errorf("checksum mismatch for %s: got sha512 %s, want %s", filepath.Base(dest), got, wantSHA512)
		}
	}
	if err := tmp.Chmod(0o644); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func GetJSON(ctx context.Context, client *http.Client, urlStr string, dst any) error {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := newRequest(ctx, urlStr)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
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
