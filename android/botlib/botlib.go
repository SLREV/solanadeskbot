// Package botlib exposes the Grok Bot night desk as a gomobile-bindable
// library for the Android APK. The WebView shell calls Start() and loads the
// returned dashboard URL.
//
// Build:
//
//	gomobile bind -target=android/arm64 -androidapi 24 -o android/app/libs/botlib.aar ./android/botlib
package botlib

import (
	"sync"

	"github.com/SLREV/androiddeskbot/pkg/bot"
)

var (
	mu      sync.Mutex
	engine  *bot.Engine
	server  *bot.Server
	lastURL string
)

// Start boots the desk on 127.0.0.1 and returns the dashboard URL (with token).
// dataDir = app-private folder (e.g. getFilesDir()) for token/state files.
func Start(dataDir string) string {
	mu.Lock()
	defer mu.Unlock()
	if server != nil {
		return lastURL
	}
	cfg := bot.LoadConfig()
	if dataDir != "" {
		cfg.DataDir = dataDir
	}
	cfg.Bind = "127.0.0.1"
	cfg.Port = 8788 // default; retry upwards bila port sibuk

	engine = bot.NewEngine(cfg)
	var url string
	var err error
	for i := 0; i < 10; i++ {
		cfg.Port = 8788 + i
		srv := bot.NewServer(cfg, engine)
		url, err = srv.Start()
		if err == nil {
			server = srv
			break
		}
	}
	if err != nil {
		engine.StopLoop()
		engine, server, lastURL = nil, nil, ""
		return ""
	}
	engine.StartLoop()
	lastURL = url
	return url
}

// Stop shuts the desk down (called from Activity.onDestroy).
func Stop() {
	mu.Lock()
	defer mu.Unlock()
	if server == nil {
		return
	}
	engine.StopLoop()
	_ = server.Stop()
	engine, server, lastURL = nil, nil, ""
}

// Version reports the build identity.
func Version() string { return "1.0.0-android" }
