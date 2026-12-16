package main

import (
	"os"

	"github.com/northhalf/git-auto-sync/internal/logging"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

// @description    Launches the standalone desktop GUI application.
//
// main initializes CLI logging, constructs the Wails App bridge, and opens the main window. When
// the user closes the window, the GUI process exits completely so background operation imposes
// zero GUI memory or GPU overhead.
func main() {
	logging.SetupLogger(os.Getenv("DEBUG") == "true")
	app := NewApp()

	err := wails.Run(&options.App{
		Title:             "Git Auto Sync",
		Width:             1000,
		Height:            680,
		MinWidth:          780,
		MinHeight:         520,
		HideWindowOnClose: false,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup: app.startup,
		Bind: []interface{}{
			app,
		},
	})
	if err != nil {
		println("Error:", err.Error())
		os.Exit(1)
	}
}
