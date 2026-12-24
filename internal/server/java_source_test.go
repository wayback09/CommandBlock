package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJavaComesFromGitHubWhenAdoptiumIsDown(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	defer ts.Close()
	mux.HandleFunc("/v3/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Adoptium API temporarily offline", http.StatusForbidden)
	})
	for major, tag := range map[string]string{"8": "jdk8u514-b01", "25": "jdk-25.0.5.1+2"} {
		repo := "/adoptium/temurin" + major + "-binaries/releases"
		mux.HandleFunc(repo+"/latest", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, repo+"/tag/"+tag, http.StatusFound)
		})
		mux.HandleFunc(repo+"/tag/", func(w http.ResponseWriter, r *http.Request) {})
		mux.HandleFunc(repo+"/download/"+tag+"/", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(sum + "  file\n"))
		})
	}
	rt := NewRuntime(t.TempDir(), ts.Client())
	rt.AdoptiumBase, rt.GitHubBase = ts.URL+"/v3", ts.URL
	for _, tc := range []struct {
		major            int
		goos, arch, want string
	}{
		{25, "windows", "amd64", "OpenJDK25U-jre_x64_windows_hotspot_25.0.5.1_2.zip"},
		{25, "darwin", "arm64", "OpenJDK25U-jre_aarch64_mac_hotspot_25.0.5.1_2.tar.gz"},
		{8, "linux", "amd64", "OpenJDK8U-jre_x64_linux_hotspot_8u514b01.tar.gz"},
	} {
		rt.GOOS, rt.GOARCH = tc.goos, tc.arch
		pkg, err := rt.findPackage(context.Background(), "jre", tc.major)
		if err != nil {
			t.Errorf("%s: %v", tc.want, err)
			continue
		}
		if pkg.name != tc.want || pkg.sum != sum || !strings.HasSuffix(pkg.link, "/"+tc.want) {
			t.Errorf("got %+v, want %s", pkg, tc.want)
		}
	}
}
