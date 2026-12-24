package agent

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/netx"
	"dev.servebuilder.app/internal/server"
	"dev.servebuilder.app/internal/workspace"
)

// stallProxy forwards TCP, and can silently black-hole its open connections.
type stallProxy struct {
	ln    net.Listener
	mu    sync.Mutex
	conns []*atomic.Bool
}

func newStallProxy(t *testing.T, target string) *stallProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &stallProxy{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				in.Close()
				continue
			}
			dead := &atomic.Bool{}
			p.mu.Lock()
			p.conns = append(p.conns, dead)
			p.mu.Unlock()
			pipe := func(dst, src net.Conn) {
				defer dst.Close()
				buf := make([]byte, 32<<10)
				for {
					n, err := src.Read(buf)
					if err != nil {
						return
					}
					if !dead.Load() {
						if _, err := dst.Write(buf[:n]); err != nil {
							return
						}
					}
				}
			}
			go pipe(out, in)
			go pipe(in, out)
		}
	}()
	return p
}

func (p *stallProxy) stall() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Store(true)
	}
}

func TestClientRecoversFromStalledConnection(t *testing.T) {
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("want HTTP/2, got %s", r.Proto)
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/models") {
			io.WriteString(w, `{"data":[{"id":"m"}]}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
	}))
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()

	proxy := newStallProxy(t, ts.Listener.Addr().String())
	tr := netx.NewTransport(200*time.Millisecond, 200*time.Millisecond)
	tr.TLSClientConfig = ts.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	defer tr.CloseIdleConnections()
	c := NewClient(Config{BaseURL: "https://" + proxy.ln.Addr().String() + "/v1", Model: "m", APIKey: "k"})
	c.HTTP = &http.Client{Transport: tr}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatalf("warm up: %v", err)
	}
	proxy.stall()
	if _, err := c.ListModels(ctx); err != nil {
		t.Fatalf("ListModels after stall: %v", err)
	}
	proxy.stall()
	if err := c.TestConnection(ctx); err != nil {
		t.Fatalf("chat after stall: %v", err)
	}
}

func TestChatDoesNotRetryAfterPartialReply(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer ts.Close()
	var got string
	_, _, err := NewClient(Config{BaseURL: ts.URL, Model: "m"}).Chat(context.Background(),
		[]Message{{Role: "user", Content: "hi"}}, nil, func(d string) { got += d })
	if err == nil || calls.Load() != 1 || got != "Hel" {
		t.Fatalf("err=%v calls=%d got=%q", err, calls.Load(), got)
	}
}

// dropDNS fails the first requests the way a lost mobile connection does.
type dropDNS struct {
	next  http.RoundTripper
	drops int
	seen  int
}

func (d *dropDNS) RoundTrip(r *http.Request) (*http.Response, error) {
	if d.seen++; d.seen <= d.drops {
		return nil, &net.OpError{Op: "dial", Err: &net.DNSError{Err: "i/o timeout", Name: r.URL.Host, IsTimeout: true, IsTemporary: true}}
	}
	return d.next.RoundTrip(r)
}

func TestChatWaitsForTheInternet(t *testing.T) {
	defer func(limit, retry time.Duration) { offlineLimit, offlineRetry = limit, retry }(offlineLimit, offlineRetry)
	offlineRetry = time.Millisecond
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"back"}}]}`))
	}))
	defer ts.Close()
	client := NewClient(Config{BaseURL: ts.URL, Model: "m"})
	drop := &dropDNS{next: http.DefaultTransport, drops: 25}
	client.HTTP = &http.Client{Transport: drop}
	var shown []string
	client.OnStatus = func(text string) { shown = append(shown, text) }
	msg, _, err := client.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil, nil)
	if err != nil || msg.Content != "back" || drop.seen != 26 {
		t.Fatalf("msg=%q err=%v tries=%d", msg.Content, err, drop.seen)
	}
	if !strings.Contains(strings.Join(shown, "\n"), "Waiting for it to come back") {
		t.Errorf("the wait was not shown: %q", shown)
	}

	offlineLimit = 20 * time.Millisecond
	client.HTTP = &http.Client{Transport: &dropDNS{drops: 1 << 30}}
	if _, _, err = client.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "did not come back") {
		t.Errorf("err=%v", err)
	}
}

func TestFirstStartIsRememberedForTheSameSetup(t *testing.T) {
	store := workspace.NewStore(t.TempDir())
	meta, _ := store.CreateProject("x")
	s := &session{r: &Runner{Store: store}, projectID: meta.ID, plan: &model.Plan{Installs: []model.InstallItem{{DownloadURL: "a"}}}}
	s.saveFirstStart(server.CheckReport{Ready: false})
	if s.savedFirstStart() != nil {
		t.Error("a failed start was remembered")
	}
	s.saveFirstStart(server.CheckReport{Ready: true})
	if s.savedFirstStart() == nil {
		t.Error("a good start was forgotten")
	}
	s.plan.Installs[0].DownloadURL = "b"
	if s.savedFirstStart() != nil {
		t.Error("another plugin needs its own first start")
	}
}
