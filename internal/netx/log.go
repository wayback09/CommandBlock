package netx

import (
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"dev.servebuilder.app/internal/applog"
)

// logged records every request: when it is sent, answered and fully received.
type logged struct{ next http.RoundTripper }

func (l logged) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	target := req.URL.Scheme + "://" + req.URL.Host + req.URL.Path
	applog.Info("net", "→ "+req.Method+" "+target, "bytes", max(req.ContentLength, 0))
	resp, err := l.next.RoundTrip(req)
	if err != nil {
		applog.Error("net", "✗ "+req.Method+" "+target, "took", time.Since(start), "error", err)
		return resp, err
	}
	write := applog.Info
	if resp.StatusCode >= 400 {
		write = applog.Error
	}
	write("net", "← "+req.Method+" "+target, "status", resp.StatusCode, "took", time.Since(start))
	resp.Body = &loggedBody{ReadCloser: resp.Body, target: target, start: start}
	return resp, nil
}

type loggedBody struct {
	io.ReadCloser
	target string
	start  time.Time
	n      int64
	once   sync.Once
}

func (b *loggedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	if err != nil {
		b.done(err)
	}
	return n, err
}

func (b *loggedBody) Close() error {
	err := b.ReadCloser.Close()
	b.done(nil)
	return err
}

func (b *loggedBody) done(err error) {
	b.once.Do(func() {
		if errors.Is(err, io.EOF) {
			err = nil
		}
		applog.Result("net", "received "+b.target, err, "bytes", b.n, "took", time.Since(b.start))
	})
}
