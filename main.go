// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"embed"
	"fmt"
	"hash/crc32"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/updater"
	"golang.org/x/sys/windows"

	"github.com/dhcgn/picture-frame-control/internal/i18n"
	"github.com/dhcgn/picture-frame-control/internal/sdg"
	"github.com/dhcgn/picture-frame-control/internal/store"
)

//go:embed all:frontend/dist
var assets embed.FS

// devServers replaces Frameo's grid servers; only server builds set it (see
// devgrid.go).
var devServers []sdg.Endpoint

func init() {
	application.RegisterEvent[SendProgress]("send:progress")
	application.RegisterEvent[SyncProgress]("sync:progress")
	application.RegisterEvent[SyncLog]("sync:log")
}

func main() {
	// After an update, the updater re-runs this program as a helper that
	// swaps in the new binary. That has to happen before anything else starts.
	updater.HandleHelperMode()

	dir, err := store.DefaultDir()
	if err != nil {
		fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		fatal(err)
	}
	i18n.SetLanguage(i18n.Resolve(st.Config().Language))
	cache, err := os.UserCacheDir()
	if err != nil {
		fatal(err)
	}
	cacheDir := filepath.Join(cache, "picture-frame-control")
	frames := NewFrameService(st, cacheDir)
	frames.dataDir = dir
	frames.servers = devServers
	im := &ImmichService{store: st}
	syncer := &SyncService{
		store: st, frames: frames, immich: im, dataDir: dir, cacheDir: cacheDir,
		emit: func(name string, data any) { application.Get().Event.Emit(name, data) },
	}
	updates := &UpdateService{}

	var window *application.WebviewWindow
	app := application.New(application.Options{
		Name:        "Picture-Frame-Control",
		Description: "Mirrors Immich albums and tags onto Frameo photo frames",
		// Two copies would overwrite each other's settings, so a second one
		// only brings up the first. Per data folder: the screenshot test runs
		// next to the real app with a folder of its own.
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: fmt.Sprintf("com.github.dhcgn.picture-frame-control-%x", crc32.ChecksumIEEE([]byte(strings.ToLower(dir)))),
			OnSecondInstanceLaunch: func(application.SecondInstanceData) {
				if window != nil {
					window.Focus() // also brings back a minimised one
				}
			},
		},
		Services: []application.Service{
			application.NewService(frames),
			application.NewService(&SettingsService{store: st, frames: frames}),
			application.NewService(im),
			application.NewService(syncer),
			application.NewService(updates),
		},
		Assets: application.AssetOptions{
			Handler:    application.AssetFileServerFS(assets),
			Middleware: frames.thumbMiddleware,
		},
	})

	updates.app = app
	if version != "dev" {
		if err := initUpdater(app); err != nil {
			log.Printf("%v (updates disabled)", err)
		} else {
			updates.enabled = true
		}
	}

	window = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "Picture-Frame-Control " + version,
		Width:            1280,
		Height:           800,
		MinWidth:         960,
		MinHeight:        600,
		BackgroundColour: application.NewRGB(221, 226, 230),
		URL:              "/",
	})

	if err := app.Run(); err != nil {
		fatal(err)
	}
}

// fatal says why the app cannot run and ends it. A windowed program has no
// console, so without the message it would just seem not to start.
func fatal(err error) {
	text, _ := windows.UTF16PtrFromString(err.Error())
	title, _ := windows.UTF16PtrFromString("Picture-Frame-Control")
	_, _ = windows.MessageBox(0, text, title, windows.MB_ICONERROR)
	log.Fatal(err)
}
