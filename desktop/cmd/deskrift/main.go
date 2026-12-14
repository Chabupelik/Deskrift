package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"

	"deskrift/internal/config"
	"deskrift/internal/encoder"
	"deskrift/internal/input"
	"deskrift/internal/monitor"
	"deskrift/internal/relay"
	"deskrift/internal/ui"
)

func acquireSingleInstanceMutex() (func(), bool) {
	return acquireNamedMutex(`Local\DeskriftAgentMutex`)
}

func acquireNamedMutex(mutexName string) (func(), bool) {
	name, err := windows.UTF16PtrFromString(mutexName)
	if err != nil {
		return func() {}, false
	}
	h, err := windows.CreateMutex(nil, false, name)
	if err == windows.ERROR_ALREADY_EXISTS {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, true
	}
	if err != nil || h == 0 {
		return func() {}, false
	}
	return func() {
		_ = windows.CloseHandle(h)
	}, false
}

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

	releaseMutex, alreadyRunning := acquireSingleInstanceMutex()
	if alreadyRunning {
		log.Printf("[startup] another Deskrift instance is already running, exiting")
		return
	}
	defer releaseMutex()

	cfg := config.Load()
	if config.IsElevated() {
		if synced, err := config.EnsureAutostartSynced(); err != nil {
			log.Printf("[autostart] sync failed: %v", err)
		} else if synced {
			cfg.Autostart = config.IsAutostartEnabled()
			_ = cfg.Save()
			log.Printf("[autostart] synchronized Task Scheduler logon task")
		}
	}

	inputHandler := input.New()
	enc := encoder.New()
	client := relay.New(cfg, enc, inputHandler)

	win := ui.NewSettingsWindow(cfg, client)
	trayApp := ui.NewTrayApp(cfg, client, win)
	win.SetOnAutostartChanged(trayApp.SetAutostartChecked)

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

	ui.AllowTaskbarCreatedMessage()
	ui.WaitForTaskbar(20 * time.Second)
	trayApp.Run(startMinimized)

	client.Stop()
	enc.Stop()
}
