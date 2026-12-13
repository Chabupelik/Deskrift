package ui

import (
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/energye/systray"
	"github.com/gonutz/wui/v2"

	"deskrift/internal/config"
	"deskrift/internal/relay"
)

// AllowTaskbarCreatedMessage permits TaskbarCreated broadcasts from medium-IL explorer.exe
// to reach an elevated Deskrift tray window across UIPI.
func AllowTaskbarCreatedMessage() {
	msgName, err := syscall.UTF16PtrFromString("TaskbarCreated")
	if err != nil {
		return
	}
	msg, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(msgName)))
	if msg != 0 {
		const msgfltAdd = 1
		_, _, _ = procChangeWindowMessageFilter.Call(msg, msgfltAdd)
	}
}

// WaitForTaskbar blocks until Windows Explorer's Shell_TrayWnd exists or timeout elapses.
func WaitForTaskbar(timeout time.Duration) {
	className, err := syscall.UTF16PtrFromString("Shell_TrayWnd")
	if err != nil {
		return
	}
	deadline := time.Now().Add(timeout)
	for {
		hwnd, _, _ := procFindWindow.Call(uintptr(unsafe.Pointer(className)), 0)
		if hwnd != 0 || time.Now().After(deadline) {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

type TrayApp struct {
	mu         sync.Mutex
	cfg        *config.Config
	client     *relay.Client
	win        *SettingsWindow
	mStatus    *systray.MenuItem
	mAutostart *systray.MenuItem
}

func NewTrayApp(cfg *config.Config, client *relay.Client, win *SettingsWindow) *TrayApp {
	return &TrayApp{
		cfg:    cfg,
		client: client,
		win:    win,
	}
}

func (t *TrayApp) Run(startMinimized bool) {
	systray.Run(func() {
		t.onReady(startMinimized)
	}, t.onExit)
}

func (t *TrayApp) onReady(startMinimized bool) {
	systray.SetIcon(CreateDefaultIcon())
	systray.SetTitle("Deskrift")
	systray.SetTooltip("Deskrift — " + t.client.GetStatus())

	systray.SetOnClick(func(menu systray.IMenu) {
		t.win.Show()
	})

	systray.SetOnRClick(func(menu systray.IMenu) {
		menu.ShowMenu()
	})

	t.mu.Lock()
	t.mStatus = systray.AddMenuItem("Статус: "+t.client.GetStatus(), "Статус подключения")
	t.mStatus.Disable()

	systray.AddSeparator()

	mSettings := systray.AddMenuItem("Настройки...", "Открыть окно настроек")
	mSettings.Click(func() {
		t.win.Show()
	})

	t.mAutostart = systray.AddMenuItemCheckbox("Автозапуск", "Запускать вместе с Windows", t.cfg.Autostart)
	t.mu.Unlock()
	t.mAutostart.Click(func() {
		t.toggleAutostart()
	})

	systray.AddSeparator()

	mQuit := systray.AddMenuItem("Выход", "Завершить работу приложения")
	mQuit.Click(func() {
		systray.Quit()
	})

	t.client.SetStatusCallback(func(status string) {
		t.UpdateStatus(status)
	})

	if !startMinimized && (t.cfg.ServerURL == "" || t.cfg.PCSecret == "") {
		t.win.Show()
	}
}

func (t *TrayApp) SetAutostartChecked(enabled bool) {
	t.mu.Lock()
	item := t.mAutostart
	t.mu.Unlock()
	if item == nil {
		return
	}
	if enabled {
		item.Check()
	} else {
		item.Uncheck()
	}
}

func (t *TrayApp) toggleAutostart() {
	newState := !t.cfg.Autostart
	if err := config.SetAutostart(newState); err != nil {
		actual := config.IsAutostartEnabled()
		t.cfg.Autostart = actual
		_ = t.cfg.Save()
		t.SetAutostartChecked(actual)
		if t.win != nil {
			t.win.SetAutostartChecked(actual)
		}
		wui.MessageBox("Deskrift", "Не удалось изменить автозапуск: "+err.Error())
		return
	}

	t.cfg.Autostart = newState
	_ = t.cfg.Save()
	t.SetAutostartChecked(newState)
	if t.win != nil {
		t.win.SetAutostartChecked(newState)
	}
}

func (t *TrayApp) UpdateStatus(status string) {
	systray.SetTooltip("Deskrift — " + status)
	t.mu.Lock()
	mStatus := t.mStatus
	t.mu.Unlock()
	if mStatus != nil {
		mStatus.SetTitle("Статус: " + status)
	}
	if t.win != nil {
		t.win.UpdateStatus(status)
	}
}

func (t *TrayApp) onExit() {
	t.client.Stop()
}
