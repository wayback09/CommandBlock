package main

import (
	"log"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"dev.servebuilder.app/internal/appui"
)

const (
	minWidth  = 920
	minHeight = 620
)

// windowSize is the size of the window the first time the app opens. On a small
// screen it leaves room for the title bar, so that the window can be moved.
func windowSize(areaWidth, areaHeight int) (width, height int) {
	width, height = 1220, 820
	if areaWidth > 0 && areaHeight > 0 {
		width = max(minWidth, min(width, areaWidth-20))
		height = max(minHeight, min(height, areaHeight-50))
	}
	return width, height
}

func main() {
	app, err := appui.New()
	if err != nil {
		log.Fatal(err)
	}
	mygo.App.SetName("CommandBlock")
	mygo.App.WhenReady(func() {
		area := mygo.Screen.PrimaryDisplay().WorkArea
		width, height := windowSize(area.Width, area.Height)
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "CommandBlock",
			Width:     width,
			Height:    height,
			MinWidth:  minWidth,
			MinHeight: minHeight,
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
