package hosting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/netx"
	"dev.servebuilder.app/internal/workspace"
)

const smallUploadLimit = 8 << 20

type Calagopus struct {
	PanelURL     string
	ServerID     string
	APIKey       string
	Client       *http.Client
	ReadyTimeout time.Duration

	mu          sync.Mutex
	baselineLog string
}

func NewCalagopus(panelURL, serverID, apiKey string, client *http.Client) *Calagopus {
	if client == nil {
		client = netx.Client(0)
	}
	return &Calagopus{
		PanelURL: strings.TrimRight(panelURL, "/"),
		ServerID: serverID,
		APIKey:   apiKey,
		Client:   client,
	}
}

func (c *Calagopus) Kind() model.HostKind { return model.HostCalagopus }

func (c *Calagopus) Capabilities() Capabilities {
	return Capabilities{List: true, Write: true, Delete: true, Power: true, Restart: true, Logs: true, Backup: true}
}

func (c *Calagopus) base() string {
	return c.PanelURL + "/api/client/servers/" + url.PathEscape(c.ServerID)
}

func apiErrorMessage(status int, data []byte) string {
	var m map[string]any
	if json.Unmarshal(data, &m) == nil {
		if s, ok := m["error"].(string); ok && s != "" {
			return s
		}
		if s, ok := m["message"].(string); ok && s != "" {
			return s
		}
		if e, ok := m["errors"]; ok {
			if b, err := json.Marshal(e); err == nil {
				return string(b)
			}
		}
	}
	s := strings.TrimSpace(string(data))
	if len(s) > 300 {
		s = s[:300]
	}
	if s == "" {
		return http.StatusText(status)
	}
	return s
}

func (c *Calagopus) api(ctx context.Context, method, suffix string, body any) (int, []byte, error) {
	u := c.base() + suffix
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "CommandBlock/0.1.0 (desktop app)")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

func (c *Calagopus) doJSON(ctx context.Context, method, suffix string, body, out any) error {
	status, data, err := c.api(ctx, method, suffix, body)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Calagopus %s %s failed (HTTP %d): %s", method, suffix, status, apiErrorMessage(status, data))
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode Calagopus response: %w", err)
		}
	}
	return nil
}

func (c *Calagopus) Test(ctx context.Context) error {
	var out struct {
		Server struct {
			Name string `json:"name"`
			UUID string `json:"uuid"`
		} `json:"server"`
	}
	return c.doJSON(ctx, http.MethodGet, "", nil, &out)
}

type calagopusEntry struct {
	Name         string `json:"name"`
	Size         int64  `json:"size"`
	SizePhysical int64  `json:"sizePhysical"`
	Directory    bool   `json:"directory"`
	File         bool   `json:"file"`
	Symlink      bool   `json:"symlink"`
	Modified     string `json:"modified"`
	Created      string `json:"created"`
}

func parseCalagopusTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.999999999Z07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func splitRel(rel string) (root, base string) {
	clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(rel, "\\", "/"), "/"))
	dir := path.Dir(clean)
	base = path.Base(clean)
	root = "/"
	if dir != "." && dir != "/" {
		root = "/" + dir
	}
	return root, base
}

func (c *Calagopus) Snapshot(ctx context.Context, paths []string) (map[string]RemoteFile, error) {
	out := map[string]RemoteFile{}
	for _, rel := range paths {
		clean, err := workspace.CleanRel(rel)
		if err != nil {
			return nil, err
		}
		root, base := splitRel(clean)
		status, data, err := c.api(ctx, http.MethodPost, "/files/stat", map[string]any{
			"root":  root,
			"files": []string{base},
		})
		if err != nil {
			return nil, err
		}
		if status == http.StatusNotFound || status == http.StatusExpectationFailed {
			continue
		}
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("Calagopus stat %s failed (HTTP %d): %s", clean, status, apiErrorMessage(status, data))
		}
		var resp struct {
			Entries []calagopusEntry `json:"entries"`
		}
		if err := json.Unmarshal(data, &resp); err != nil {
			return nil, fmt.Errorf("decode Calagopus stat: %w", err)
		}
		for _, e := range resp.Entries {
			if e.Name != base {
				continue
			}
			if e.Directory || e.Symlink {
				continue
			}
			out[clean] = RemoteFile{
				Path:    clean,
				Size:    e.Size,
				ModTime: parseCalagopusTime(e.Modified),
			}
			break
		}
	}
	return out, nil
}

func resolvePanelURL(panel, raw string) (string, error) {
	if raw == "" {
		return "", errors.New("empty URL")
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw, nil
	}
	base, err := url.Parse(panel)
	if err != nil {
		return "", err
	}
	target, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	return base.ResolveReference(target).String(), nil
}

func (c *Calagopus) downloadURL(ctx context.Context, rel string) (string, error) {
	root, base := splitRel(rel)
	q := url.Values{}
	q.Set("root", root)
	q.Add("files", base)
	status, data, err := c.api(ctx, http.MethodGet, "/files/download?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("Calagopus download %s failed (HTTP %d): %s", rel, status, apiErrorMessage(status, data))
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("decode Calagopus download URL: %w", err)
	}
	if out.URL == "" {
		return "", errors.New("Calagopus returned an empty download URL")
	}
	return resolvePanelURL(c.PanelURL, out.URL)
}

func (c *Calagopus) Download(ctx context.Context, rel string, w io.Writer) error {
	clean, err := workspace.CleanRel(rel)
	if err != nil {
		return err
	}
	u, err := c.downloadURL(ctx, clean)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := c.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("download %s failed (HTTP %d): %s", clean, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	_, err = io.Copy(w, resp.Body)
	return err
}

func (c *Calagopus) uploadBaseURL(ctx context.Context) (string, error) {
	status, data, err := c.api(ctx, http.MethodGet, "/files/upload", nil)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("Calagopus upload URL failed (HTTP %d): %s", status, apiErrorMessage(status, data))
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("decode Calagopus upload URL: %w", err)
	}
	if out.URL == "" {
		return "", errors.New("Calagopus returned an empty upload URL")
	}
	return resolvePanelURL(c.PanelURL, out.URL)
}

func withQuery(raw, key, value string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (c *Calagopus) ensureDirs(ctx context.Context, dirs []string) error {
	seen := map[string]bool{}
	for _, dir := range dirs {
		dir = path.Clean("/" + strings.TrimPrefix(dir, "/"))
		if dir == "/" || seen[dir] {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(dir, "/"), "/")
		root := "/"
		for _, part := range parts {
			if part == "" {
				continue
			}
			key := path.Join(root, part)
			if !seen[key] {
				status, data, err := c.api(ctx, http.MethodPost, "/files/create-directory", map[string]any{
					"root": root,
					"name": part,
				})
				if err != nil {
					return err
				}
				if status == http.StatusUnauthorized || status == http.StatusForbidden {
					return fmt.Errorf("Calagopus cannot create directory %s (HTTP %d): %s", key, status, apiErrorMessage(status, data))
				}
				// Existing directories may answer with a conflict/expectation error.
				if status == http.StatusNotFound {
					return fmt.Errorf("Calagopus directory %s not found (HTTP 404): %s", key, apiErrorMessage(status, data))
				}
				seen[key] = true
			}
			root = key
		}
	}
	return nil
}

func (c *Calagopus) uploadSimple(ctx context.Context, rel, localPath string, progress func(Progress)) error {
	root, base := splitRel(rel)
	baseURL, err := c.uploadBaseURL(ctx)
	if err != nil {
		return err
	}
	target, err := withQuery(baseURL, "directory", root)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("files", base)
	if err != nil {
		return err
	}
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(part, f)
	closeErr := f.Close()
	closeMErr := mw.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if closeMErr != nil {
		return closeMErr
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("upload %s failed (HTTP %d): %s", rel, resp.StatusCode, apiErrorMessage(resp.StatusCode, data))
	}
	if progress != nil {
		progress(Progress{Stage: "upload", Message: rel, Done: n, Total: n})
	}
	return nil
}

func headerInt(h http.Header, k string) (int64, bool) {
	v := strings.TrimPrefix(strings.TrimSpace(h.Get(k)), "?")
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil
}

func (c *Calagopus) uploadResumable(ctx context.Context, rel, localPath string, progress func(Progress)) error {
	baseURL, err := c.uploadBaseURL(ctx)
	if err != nil {
		return err
	}
	u, err := withQuery(baseURL, "directory", "/")
	if err != nil {
		return err
	}
	u, err = withQuery(u, "file", rel)
	if err != nil {
		return err
	}
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	total := info.Size()

	head := func(target string) (int64, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
		if err != nil {
			return 0, err
		}
		resp, err := c.Client.Do(req)
		if err != nil {
			return 0, err
		}
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return 0, fmt.Errorf("upload probe %s failed (HTTP %d)", rel, resp.StatusCode)
		}
		off, _ := headerInt(resp.Header, "Upload-Offset")
		return off, nil
	}
	offset, err := head(u)
	if err != nil {
		return err
	}
	if offset > total {
		return fmt.Errorf("remote partial upload of %s is larger than the local file", rel)
	}
	if progress != nil && offset > 0 {
		progress(Progress{Stage: "upload", Message: rel, Done: offset, Total: total})
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	const chunkSize = 8 << 20
	retries := 0
	for offset < total || (total == 0 && offset == 0) {
		remaining := total - offset
		n := int64(chunkSize)
		if remaining < n {
			n = remaining
		}
		buf := make([]byte, n)
		if n > 0 {
			if _, err := io.ReadFull(f, buf); err != nil {
				return err
			}
		}
		last := offset+n >= total
		req, err := http.NewRequestWithContext(ctx, http.MethodPatch, u, bytes.NewReader(buf))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/offset+octet-stream")
		req.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
		req.Header.Set("Upload-Length", strconv.FormatInt(total, 10))
		if last {
			req.Header.Set("Upload-Complete", "?1")
		}
		resp, err := c.Client.Do(req)
		if err != nil {
			retries++
			if retries > 3 {
				return err
			}
			time.Sleep(time.Duration(retries) * time.Second)
			if _, serr := f.Seek(offset, io.SeekStart); serr != nil {
				return serr
			}
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			newOffset, ok := headerInt(resp.Header, "Upload-Offset")
			if !ok {
				newOffset = offset + n
			}
			offset = newOffset
			retries = 0
			last = offset >= total
			if progress != nil {
				progress(Progress{Stage: "upload", Message: rel, Done: offset, Total: total})
			}
		case resp.StatusCode == http.StatusConflict:
			realOffset, ok := headerInt(resp.Header, "Upload-Offset")
			if !ok {
				realOffset, err = head(u)
				if err != nil {
					return err
				}
			}
			offset = realOffset
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				return err
			}
			retries++
			if retries > 5 {
				return fmt.Errorf("upload %s kept conflicting at offset %d", rel, offset)
			}
		case resp.StatusCode == http.StatusUnauthorized:
			retries++
			if retries > 2 {
				return fmt.Errorf("upload %s unauthorized: %s", rel, apiErrorMessage(resp.StatusCode, data))
			}
			baseURL, err = c.uploadBaseURL(ctx)
			if err != nil {
				return err
			}
			u, _ = withQuery(baseURL, "directory", "/")
			u, _ = withQuery(u, "file", rel)
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				return err
			}
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			retries++
			if retries > 4 {
				return fmt.Errorf("upload %s failed (HTTP %d): %s", rel, resp.StatusCode, apiErrorMessage(resp.StatusCode, data))
			}
			time.Sleep(time.Duration(retries) * time.Second)
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				return err
			}
		default:
			return fmt.Errorf("upload %s failed (HTTP %d): %s", rel, resp.StatusCode, apiErrorMessage(resp.StatusCode, data))
		}
		if last && offset >= total {
			break
		}
	}
	return nil
}

func (c *Calagopus) Deploy(ctx context.Context, b Bundle, progress func(Progress)) error {
	if progress == nil {
		progress = func(Progress) {}
	}
	if b.WorkspaceDir == "" {
		return errors.New("deploy bundle has no workspace folder")
	}
	var dirs []string
	for _, rel := range b.Update {
		clean, err := workspace.CleanRel(rel)
		if err != nil {
			return err
		}
		root, _ := splitRel(clean)
		dirs = append(dirs, root)
	}
	progress(Progress{Stage: "prepare", Message: "Checking server folders"})
	if err := c.ensureDirs(ctx, dirs); err != nil {
		return err
	}
	var doneBytes int64
	totalBytes := b.TotalBytes
	if totalBytes <= 0 {
		for _, rel := range b.Update {
			if p, err := workspace.SafeJoin(b.WorkspaceDir, rel); err == nil {
				if info, err := os.Stat(p); err == nil {
					totalBytes += info.Size()
				}
			}
		}
	}
	for _, rel := range b.Update {
		clean, err := workspace.CleanRel(rel)
		if err != nil {
			return err
		}
		localPath, err := workspace.SafeJoin(b.WorkspaceDir, clean)
		if err != nil {
			return err
		}
		info, err := os.Stat(localPath)
		if err != nil {
			return err
		}
		progress(Progress{Stage: "upload", Message: clean, Done: doneBytes, Total: totalBytes})
		if info.Size() <= smallUploadLimit {
			err = c.uploadSimple(ctx, clean, localPath, nil)
		} else {
			err = c.uploadResumable(ctx, clean, localPath, func(p Progress) {
				progress(Progress{Stage: "upload", Message: clean, Done: doneBytes + p.Done, Total: totalBytes})
			})
		}
		if err != nil {
			return err
		}
		doneBytes += info.Size()
		progress(Progress{Stage: "upload", Message: clean, Done: doneBytes, Total: totalBytes})
	}
	for _, rel := range b.Deletes {
		clean, err := workspace.CleanRel(rel)
		if err != nil {
			return err
		}
		status, data, err := c.api(ctx, http.MethodPost, "/files/delete", map[string]any{
			"root":      "/",
			"files":     []string{clean},
			"permanent": true,
		})
		if err != nil {
			return err
		}
		if status == http.StatusNotFound || status == http.StatusExpectationFailed {
			continue
		}
		if status < 200 || status >= 300 {
			return fmt.Errorf("Calagopus delete %s failed (HTTP %d): %s", clean, status, apiErrorMessage(status, data))
		}
	}
	return nil
}

func (c *Calagopus) captureLogs(ctx context.Context) (string, error) {
	status, data, err := c.api(ctx, http.MethodGet, "/logs?lines=300", nil)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("Calagopus logs failed (HTTP %d): %s", status, apiErrorMessage(status, data))
	}
	return string(data), nil
}

func (c *Calagopus) resourceState(ctx context.Context) (string, error) {
	var out struct {
		Resources struct {
			State string `json:"state"`
		} `json:"resources"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/resources", nil, &out); err != nil {
		return "", err
	}
	return out.Resources.State, nil
}

func (c *Calagopus) Power(ctx context.Context, action PowerAction) error {
	actionStr := string(action)
	if action == PowerStart || action == PowerRestart {
		if logs, err := c.captureLogs(ctx); err == nil {
			c.mu.Lock()
			c.baselineLog = logs
			c.mu.Unlock()
		} else {
			c.mu.Lock()
			c.baselineLog = ""
			c.mu.Unlock()
		}
	}
	status, data, err := c.api(ctx, http.MethodPost, "/power", map[string]any{"action": actionStr})
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Calagopus power %s failed (HTTP %d): %s", actionStr, status, apiErrorMessage(status, data))
	}
	if action == PowerStop {
		deadline := time.Now().Add(2 * time.Minute)
		for {
			state, err := c.resourceState(ctx)
			if err == nil && state == "offline" {
				return nil
			}
			if time.Now().After(deadline) {
				if err != nil {
					return fmt.Errorf("server did not stop in time: %w", err)
				}
				return fmt.Errorf("server did not stop in time (state %q)", state)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
	return nil
}

func logBoundaryIndex(lines []string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		lower := strings.ToLower(lines[i])
		if strings.Contains(lower, "starting minecraft server") || strings.Contains(lower, "loading libraries") ||
			strings.Contains(lower, "starting server") {
			return i
		}
	}
	return -1
}

func (c *Calagopus) WaitReady(ctx context.Context, timeout time.Duration, progress func(Progress)) (LogReport, error) {
	var report LogReport
	if progress == nil {
		progress = func(Progress) {}
	}
	if timeout <= 0 {
		timeout = c.ReadyTimeout
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	c.mu.Lock()
	baseline := c.baselineLog
	c.mu.Unlock()
	deadline := time.Now().Add(timeout)
	consecutiveErrs := 0
	for {
		status, data, err := c.api(ctx, http.MethodGet, "/logs?lines=300", nil)
		if err != nil {
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			consecutiveErrs++
			if consecutiveErrs >= 5 {
				return report, fmt.Errorf("read server console: %w", err)
			}
		} else if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return report, fmt.Errorf("Calagopus logs unavailable (HTTP %d): %s — the API key needs control.read-console", status, apiErrorMessage(status, data))
		} else if status < 200 || status >= 300 {
			consecutiveErrs++
			if consecutiveErrs >= 5 {
				return report, fmt.Errorf("Calagopus logs failed (HTTP %d): %s", status, apiErrorMessage(status, data))
			}
		} else {
			consecutiveErrs = 0
			text := string(data)
			lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
			var active []string
			if idx := logBoundaryIndex(lines); idx >= 0 {
				active = lines[idx+1:]
			} else {
				active = lastNonEmptyLines(lines, 12)
			}
			ready := false
			for _, l := range lastNonEmptyLines(active, 30) {
				if logIsReadyLine(l) {
					ready = true
					break
				}
			}
			changed := text != baseline
			if ready && changed {
				report.Ready = true
				report.Lines = lastNonEmptyLines(lines, 40)
				report.Errors = collectLogErrors(active)
				return report, nil
			}
			report.Errors = collectLogErrors(active)
			progress(Progress{Stage: "startup", Message: "Waiting for the server to finish starting"})
		}
		if time.Now().After(deadline) {
			report.TimedOut = true
			return report, nil
		}
		select {
		case <-ctx.Done():
			return report, ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func collectLogErrors(lines []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range lastNonEmptyLines(lines, 120) {
		if !logIsErrorLine(l) || seen[l] {
			continue
		}
		seen[l] = true
		if len(l) > 400 {
			l = l[:400]
		}
		out = append(out, l)
		if len(out) >= 12 {
			break
		}
	}
	return out
}

func (c *Calagopus) Close() error { return nil }
