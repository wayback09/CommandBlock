package appui

import (
	"dev.servebuilder.app/internal/applog"
	"github.com/egoist/mygo/ui"
)

// logText records each message the user is shown through sig.
func logText(area string, sig *ui.Signal[string]) {
	ui.Watch(sig.Get, func(v, _ string) {
		if v != "" {
			applog.Info(area, "shown: "+v)
		}
	})
}
