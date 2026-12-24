package server

import (
	"archive/zip"
	"context"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

// quietLimits is how many quiet periods a starting server gets in total: it may
// take long as long as it keeps printing, but not forever.
const quietLimits = 5

// FetchVanilla downloads the Minecraft file Paper needs before its first start.
// Paper would fetch it too, but starts from zero whenever the connection drops.
func FetchVanilla(ctx context.Context, client *http.Client, workspaceDir, launchFile string, emit func(Progress)) error {
	sum, link, name, ok := vanillaDownload(filepath.Join(workspaceDir, launchFile))
	if !ok {
		return nil // not a Paper launcher, or one that brings everything along
	}
	dest := filepath.Join(workspaceDir, "cache", name)
	if checkHashes(dest, name, sum, "") == nil {
		return nil
	}
	return DownloadFile(ctx, client, link, dest, sum, "", func(p Progress) {
		if emit != nil {
			p.Stage, p.Message = "server", "Minecraft"+strings.TrimPrefix(p.Message, name)
			emit(p)
		}
	})
}

// vanillaDownload reads what the launcher would download: checksum, address and file name.
func vanillaDownload(jar string) (sum, link, name string, ok bool) {
	zr, err := zip.OpenReader(jar)
	if err != nil {
		return
	}
	defer zr.Close()
	f, err := zr.Open("META-INF/download-context")
	if err != nil {
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return
	}
	parts := strings.Split(strings.TrimSpace(string(data)), "\t")
	if len(parts) != 3 || len(parts[0]) != 64 || parts[2] != filepath.Base(parts[2]) || strings.HasPrefix(parts[2], ".") {
		return
	}
	if u, err := url.Parse(parts[1]); err != nil || (u.Scheme != "https" && u.Hostname() != "127.0.0.1") {
		return
	}
	return parts[0], parts[1], parts[2], true
}

// quietTimer fires after a quiet period without output, or when the total is used up.
type quietTimer struct {
	*time.Timer
	quiet time.Duration
	end   time.Time
}

func newQuietTimer(quiet time.Duration) *quietTimer {
	return &quietTimer{Timer: time.NewTimer(quiet), quiet: quiet, end: time.Now().Add(quietLimits * quiet)}
}

func (q *quietTimer) heard() { q.Reset(min(q.quiet, max(time.Until(q.end), 0))) }
