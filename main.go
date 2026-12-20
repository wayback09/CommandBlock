package main

import (
	"log"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/appui"
)

func main() {
	app, err := appui.New()
	if err != nil {
		log.Fatal(err)
	}
	mygo.App.SetName("CommandBlock")
	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "CommandBlock",
			Width:     1220,
			Height:    820,
			MinWidth:  920,
			MinHeight: 620,
			StateKey:  "main",
			Content:   ui.View(app.View),
		})
		app.AttachWindow(win)
	})
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) {
		app.Shutdown()
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
