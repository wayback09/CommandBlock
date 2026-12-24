package server

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/workspace"
)

// TestRealPaperStarts downloads the real Java and Paper and starts them on this
// system. The Minecraft EULA is not accepted, so Paper must stop and ask for it.
func TestRealPaperStarts(t *testing.T) {
	if os.Getenv("COMMANDBLOCK_LIVE") == "" {
		t.Skip("set COMMANDBLOCK_LIVE=1 to download and start the real server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	client := &http.Client{}
	rt := NewRuntime(t.TempDir(), client)
	m := NewManager(rt, client)
	store := workspace.NewStore(t.TempDir())
	meta, err := store.CreateProject("Live")
	if err != nil {
		t.Fatal(err)
	}
	sw, err := m.ResolveSoftware(ctx, model.LoaderPaper, "latest", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Paper %s build %s, Java %d", sw.MCVersion, sw.Build, sw.JavaMajor)
	st, err := m.InstallSoftware(ctx, store, meta.ID, sw, nil)
	if err != nil {
		t.Fatal(err)
	}
	java, err := rt.ensureManaged(ctx, "jre", sw.JavaMajor, nil) // not one that is already installed
	if err != nil {
		t.Fatal(err)
	}
	dir := store.WorkspaceDir(meta.ID)
	if err := FetchVanilla(ctx, client, dir, st.LaunchFile, nil); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, java.JavaPath, "-Xmx1024M", "-jar", st.LaunchFile, "nogui")
	cmd.Dir, cmd.Env = dir, envWith(java.JavaPath)
	out, err := cmd.CombinedOutput()
	if !strings.Contains(string(out), "agree to the EULA") {
		t.Fatalf("Paper did not get as far as the EULA: %v\n%s", err, tailLines(string(out), 60))
	}
}
