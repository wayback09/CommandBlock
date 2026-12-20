package main

import (
	"testing"

	"dev.servebuilder.app/internal/appui"
	"dev.servebuilder.app/internal/hosting"
)

func TestAppConstructs(t *testing.T) {
	a := appui.NewApp(t.TempDir(), t.TempDir(), hosting.NewMemorySecrets())
	if a.Store == nil || a.Catalog == nil || a.Deploy == nil {
		t.Fatal("app did not initialize")
	}
}
