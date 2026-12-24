package netx

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"dev.servebuilder.app/internal/applog"
)

func TestRequestsAreLoggedWithoutCredentials(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(applog.Close)
	if err := applog.Init(dir); err != nil {
		t.Fatal(err)
	}
	defer applog.Close()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer top-secret" {
			t.Error("the real request lost its key")
		}
		http.Error(w, "slow down", 429)
	}))
	req, _ := http.NewRequest("GET", ts.URL+"/v1/models?token=top-secret", nil)
	req.Header.Set("Authorization", "Bearer top-secret")
	resp, err := Client(0).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	ts.Close()
	if _, err := Client(0).Do(req); err == nil {
		t.Fatal("closed server answered")
	}
	data, _ := os.ReadFile(applog.Path())
	got := string(data)
	for _, want := range []string{"→ GET " + ts.URL + "/v1/models", "status=429", "bytes=10", "✗ GET", "refused"} {
		if !strings.Contains(got, want) {
			t.Errorf("log is missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "top-secret") {
		t.Errorf("key leaked:\n%s", got)
	}
}
