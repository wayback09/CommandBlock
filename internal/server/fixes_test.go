package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

func TestVersionRules(t *testing.T) {
	for v, want := range map[string]int{"1.16.5": 11, "1.20.4": 17, "1.21.11": 21, "26.1": 25, "26.4.1": 25} {
		if got := JavaMajorFor(v); got != want {
			t.Errorf("JavaMajorFor(%s) = %d, want %d", v, got, want)
		}
	}
	for v, want := range map[string]string{"1.21": "21.0.", "1.21.4": "21.4.", "26.4": "26.4.0.", "26.4.1": "26.4.1."} {
		if got := neoForgePrefix(v); got != want {
			t.Errorf("neoForgePrefix(%s) = %q, want %q", v, got, want)
		}
	}
	for v, want := range map[string]string{"21.0.167": "1.21", "21.1.180": "1.21.1", "26.1.0.3": "26.1", "26.4.1.5-beta": "26.4.1"} {
		if got := neoForgeMinecraft(v); got != want {
			t.Errorf("neoForgeMinecraft(%s) = %q, want %q", v, got, want)
		}
	}
	if maxVersion([]string{"26.4.1.5-beta", "26.4.1.10-beta"}) != "26.4.1.10-beta" || compareVersions("1.21.11", "1.21.4") <= 0 || compareVersions("26.4-rc-2", "26.4") >= 0 {
		t.Error("versions compared wrongly")
	}
}

func TestLocalMemory(t *testing.T) {
	for _, c := range [][3]int{{2048, 1833, 1065}, {2048, 16384, 2048}, {4096, 0, 4096}, {2048, 1000, 512}} {
		if got := localMemory(c[0], c[1]); got != c[2] {
			t.Errorf("localMemory(%d, %d) = %d, want %d", c[0], c[1], got, c[2])
		}
	}
}

func TestErrorLines(t *testing.T) {
	for line, want := range map[string]bool{
		"[12:00:00 INFO]: [Essentials] Loaded error messages": false,
		"[12:00:00 WARN]: Exception while checking updates":   false,
		"[12:00:00 ERROR]: Error occurred while enabling X":   true,
		"[12:00:00 WARN]: **** FAILED TO BIND TO PORT!":       true,
		"Caused by: java.lang.NullPointerException":           true,
	} {
		if got := isErrorLine(line); got != want {
			t.Errorf("isErrorLine(%q) = %v", line, got)
		}
	}
}

func TestPruneManagedJarsKeepsUserFiles(t *testing.T) {
	store := workspace.NewStore(t.TempDir())
	meta, _ := store.CreateProject("Prune")
	for _, rel := range []string{"plugins/old-1.0.jar", "plugins/keep.jar", "plugins/kit.jar", "plugins/mine.jar"} {
		p, _ := store.WorkspacePath(meta.ID, rel)
		if err := workspace.WriteFileAtomic(p, []byte(rel), 0o644); err != nil {
			t.Fatal(err)
		}
		if rel != "plugins/mine.jar" {
			_ = store.RecordManaged(meta.ID, rel, "jar", "x")
		}
	}
	plan := &model.Plan{Spec: model.ServerSpec{Loader: model.LoaderPaper},
		Installs:  []model.InstallItem{{ProjectID: "k", FileName: "keep.jar", Target: "plugins"}},
		Generated: []model.GeneratedItem{{Slug: "kit"}}}
	removed, err := PruneManagedJars(store, meta.ID, plan)
	if err != nil || strings.Join(removed, ",") != "old-1.0.jar" {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	for rel, want := range map[string]bool{"plugins/old-1.0.jar": false, "plugins/keep.jar": true, "plugins/kit.jar": true, "plugins/mine.jar": true} {
		p, _ := store.WorkspacePath(meta.ID, rel)
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s exists=%v, want %v", rel, err == nil, want)
		}
	}
}

func TestServerPropertiesFollowChangedPreferences(t *testing.T) {
	store := workspace.NewStore(t.TempDir())
	meta, _ := store.CreateProject("Props")
	spec := model.ServerSpec{Loader: model.LoaderPaper, MOTD: "Hi"}
	spec.ApplyDefaults()
	if _, err := EnsureServerProperties(store, meta.ID, spec); err != nil {
		t.Fatal(err)
	}
	p, _ := store.WorkspacePath(meta.ID, "server.properties")
	data, _ := os.ReadFile(p)
	_ = os.WriteFile(p, SetProperties(data, map[string]string{"motd": "Edited", "view-distance": "6"}), 0o644)
	spec.MaxPlayers = 50
	if _, err := EnsureServerProperties(store, meta.ID, spec); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(p)
	got := ParseProperties(data)
	if got["max-players"] != "50" || got["motd"] != "Edited" || got["view-distance"] != "6" {
		t.Fatalf("properties = %v", got)
	}
}

// flakyFile serves data but cuts every connection after chunk bytes.
func flakyFile(t *testing.T, data []byte, chunk int, ranges bool) (url string, calls, sent *int) {
	calls, sent = new(int), new(int)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		start := 0
		w.Header().Set("ETag", `"v1"`)
		if h := r.Header.Get("Range"); h != "" && ranges {
			fmt.Sscanf(h, "bytes=%d-", &start)
			if start >= len(data) {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(data)))
				w.WriteHeader(416)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
			w.Header().Set("Content-Length", strconv.Itoa(len(data)-start))
			w.WriteHeader(206)
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		}
		end := min(start+chunk, len(data))
		_, _ = w.Write(data[start:end])
		*sent += end - start
		if end < len(data) {
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
	}))
	t.Cleanup(ts.Close)
	return ts.URL, calls, sent
}

func fastRetries(t *testing.T) {
	old := downloadRetryDelay
	downloadRetryDelay = time.Millisecond
	t.Cleanup(func() { downloadRetryDelay = old })
}

func TestDownloadContinuesAfterEveryDrop(t *testing.T) {
	fastRetries(t)
	data := bytes.Repeat([]byte("0123456789abcdef"), 64<<10) // 1 MB
	sum := sha256.Sum256(data)
	for _, want := range []string{hex.EncodeToString(sum[:]), ""} { // with and without a known checksum
		url, calls, sent := flakyFile(t, data, 100_000, true)
		dir := t.TempDir()
		dest := filepath.Join(dir, "server.jar")
		if err := DownloadFile(context.Background(), http.DefaultClient, url, dest, want, "", nil); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(dest)
		if !bytes.Equal(got, data) || *calls != 11 || *sent != len(data) {
			t.Fatalf("want=%q: %d bytes, %d calls, %d sent", want, len(got), *calls, *sent)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Fatalf("leftovers: %v", entries)
		}
	}
}

func TestDownloadSurvivesRestartAndDamage(t *testing.T) {
	fastRetries(t)
	data := bytes.Repeat([]byte("x1y2"), 50_000)
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])
	dir := t.TempDir()
	dest := filepath.Join(dir, "a.jar")

	url, _, _ := flakyFile(t, data, 60_000, true)
	ctx, cancel := context.WithCancel(context.Background())
	err := DownloadFile(ctx, http.DefaultClient, url, dest, want, "", func(p Progress) {
		if strings.Contains(p.Message, "connection dropped") {
			cancel()
		}
	})
	if err == nil {
		t.Fatal("cancelled download succeeded")
	}
	parts, _ := filepath.Glob(filepath.Join(dir, ".sbdl-*.part"))
	if len(parts) != 1 {
		t.Fatalf("partial file not kept: %v", parts)
	}
	// Damage what was kept: the checksum must catch it and the file be fetched again.
	if err := os.WriteFile(parts[0], bytes.Repeat([]byte("?"), 60_000), 0o600); err != nil {
		t.Fatal(err)
	}
	url2 := url
	if err := DownloadFile(context.Background(), http.DefaultClient, url2, dest, want, "", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("damaged download was installed")
	}
}

func TestDownloadGivesUpWithoutProgress(t *testing.T) {
	fastRetries(t)
	url, calls, _ := flakyFile(t, []byte("0123456789"), 0, true)
	err := DownloadFile(context.Background(), http.DefaultClient, url, filepath.Join(t.TempDir(), "f.jar"), "", "", nil)
	if err == nil || !strings.Contains(err.Error(), "keeps dropping") || *calls > 20 {
		t.Fatalf("err=%v calls=%d", err, *calls)
	}
}

func TestKillReachesScriptChildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test")
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "eula.txt"), []byte("eula=true\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "run.sh"), []byte("sleep 30\necho never\n"), 0o755)
	r := NewRunner(nil, nil)
	if err := r.Start(dir, "/usr/bin/java", model.SoftwareState{LaunchKind: model.LaunchScript, LaunchFile: "run.sh"}, 512); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	r.Kill()
	if r.Status().Running || time.Since(start) > 2*time.Second {
		t.Fatalf("script child survived the kill: %+v after %v", r.Status(), time.Since(start))
	}
}

func TestFetchVanillaBeforeFirstStart(t *testing.T) {
	fastRetries(t)
	data := bytes.Repeat([]byte("mojang"), 40_000)
	sum := sha256.Sum256(data)
	url, calls, _ := flakyFile(t, data, 100_000, true)
	dir := t.TempDir()
	jar := func(context string) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create("META-INF/download-context")
		_, _ = w.Write([]byte(context))
		_ = zw.Close()
		if err := os.WriteFile(filepath.Join(dir, "server.jar"), buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	jar(hex.EncodeToString(sum[:]) + "\t" + url + "\tmojang_1.jar")
	dest := filepath.Join(dir, "cache", "mojang_1.jar")
	_ = os.MkdirAll(filepath.Dir(dest), 0o755)
	_ = os.WriteFile(dest, []byte("half a file Paper left behind"), 0o644)
	var last Progress
	fetch := func() {
		t.Helper()
		if err := FetchVanilla(context.Background(), http.DefaultClient, dir, "server.jar", func(p Progress) { last = p }); err != nil {
			t.Fatal(err)
		}
	}
	fetch()
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) || last.Message != "Minecraft: 234 of 234 KB" {
		t.Fatalf("%d bytes, last=%+v", len(got), last)
	}
	before := *calls
	fetch()
	if *calls != before {
		t.Error("a good file was downloaded again")
	}
	jar(hex.EncodeToString(sum[:]) + "\t" + url + "\t../evil.jar")
	fetch()
	if _, err := os.Stat(filepath.Join(dir, "evil.jar")); err == nil || *calls != before {
		t.Error("wrote outside the cache folder")
	}
}

func TestStartingServerMayBeSlowWhileItPrints(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test")
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "eula.txt"), []byte("eula=true\n"), 0o644)
	java := writeFakeJava(t, t.TempDir(), `#!/bin/sh
for i in 1 2 3 4 5 6 7 8; do echo "Preparing $i"; sleep 0.2; done
echo "[INFO] Done (1.0s)! For help, type \"help\""
read x
`)
	sw := model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "1.21.4", JavaMajor: 21, LaunchKind: model.LaunchJar, LaunchFile: "server.jar"}
	report, err := RunCheck(context.Background(), dir, java, sw, 512, 700*time.Millisecond, nil)
	if err != nil || !report.Ready {
		t.Fatalf("a slow but busy server was given up on: %+v %v", report, err)
	}
}

func TestFailedTestStartLeavesNoHalfMadeWorld(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test")
	}
	sw := model.SoftwareState{Loader: model.LoaderPaper, MCVersion: "1.21.4", JavaMajor: 21, LaunchKind: model.LaunchJar, LaunchFile: "server.jar"}
	crash := "mkdir -p smp smp_nether; echo half > smp/level.dat; exit 1\n"
	ready := "mkdir -p smp; echo full > smp/level.dat; echo '[INFO] Done (1.0s)! For help, type \"help\"'; read x\n"
	for _, tc := range []struct {
		name, script, before, want string
	}{
		{"crash in a new world", crash, "", ""},
		{"crash in an existing world", crash, "played", "half"},
		{"clean start", ready, "", "full"},
	} {
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "eula.txt"), []byte("eula=true\n"), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level-name=smp\n"), 0o644)
		level := filepath.Join(dir, "smp", "level.dat")
		if tc.before != "" {
			_ = os.MkdirAll(filepath.Dir(level), 0o755)
			_ = os.WriteFile(level, []byte(tc.before), 0o644)
		}
		java := writeFakeJava(t, t.TempDir(), "#!/bin/sh\n"+tc.script)
		if _, err := RunCheck(context.Background(), dir, java, sw, 512, 5*time.Second, nil); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(level)
		if strings.TrimSpace(string(got)) != tc.want {
			t.Errorf("%s: level.dat = %q, want %q", tc.name, got, tc.want)
		}
		if _, err := os.Stat(filepath.Join(dir, "smp_nether")); err == nil {
			t.Errorf("%s: a half-made nether is left", tc.name)
		}
	}
	if got := missingWorlds(t.TempDir() + "/none"); len(got) != 3 {
		t.Errorf("default worlds: %v", got)
	}
}

func TestHarmlessErrorLines(t *testing.T) {
	for line, want := range map[string]bool{
		"[19:44:09 ERROR]: [PaperVersionFetcher] Error while parsing version list":                 false,
		"[19:44:14 ERROR]: *** Error obtaining version information! Cannot fetch version info ***": false,
		"[19:44:03 ERROR]: Nag author(s): '[md_5]' of 'Essentials v2.22.1'":                        false,
		"[19:44:03 ERROR]: Error occurred while enabling Shop v1":                                  true,
	} {
		if isErrorLine(line) != want {
			t.Errorf("isErrorLine(%q) = %v", line, !want)
		}
	}
}
