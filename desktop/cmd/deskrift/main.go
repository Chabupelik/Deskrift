package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"

	"deskrift/internal/config"
	"deskrift/internal/encoder"
	"deskrift/internal/input"
	"deskrift/internal/monitor"
	"deskrift/internal/relay"
	"deskrift/internal/ui"
)

func setupLogging() {
	appData := os.Getenv("APPDATA")
	if appData == "" {
		return
	}
	dir := filepath.Join(appData, "Deskrift")
	_ = os.MkdirAll(dir, 0755)
	logPath := filepath.Join(dir, "deskrift.log")
	if info, err := os.Stat(logPath); err == nil && info.Size() > 512*1024 {
		_ = os.Remove(logPath)
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err == nil {
		log.SetOutput(f)
		log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	}
}

func main() {
	monitor.EnableDPIAwareness()
	setupLogging()

	trayFlag := flag.Bool("tray", false, "Start minimized to system tray")
	flag.Parse()

	cfg := config.Load()

	inputHandler := input.New()
	enc := encoder.New()
	client := relay.New(cfg, enc, inputHandler)

	win := ui.NewSettingsWindow(cfg, client)
	trayApp := ui.NewTrayApp(cfg, client, win)

	go func() {
		_ = client.Run()
	}()

	startMinimized := *trayFlag
	if !startMinimized {
		for _, arg := range os.Args[1:] {
			if arg == "--tray" || arg == "-tray" {
				startMinimized = true
				break
			}
		}
	}

	trayApp.Run(startMinimized)

	client.Stop()
	enc.Stop()
}
