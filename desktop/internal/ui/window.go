package ui

import (
	"strings"
	"sync"
	"syscall"

	"github.com/gonutz/wui/v2"

	"deskrift/internal/config"
	"deskrift/internal/relay"
)

var (
	user32                        = syscall.NewLazyDLL("user32.dll")
	procShowWindow                = user32.NewProc("ShowWindow")
	procSetForegroundWindow       = user32.NewProc("SetForegroundWindow")
	procFindWindow                = user32.NewProc("FindWindowW")
	procRegisterWindowMessage     = user32.NewProc("RegisterWindowMessageW")
	procChangeWindowMessageFilter = user32.NewProc("ChangeWindowMessageFilter")
)

const (
	swHide = 0
	swShow = 5
)

type SettingsWindow struct {
	mu                 sync.Mutex
	cfg                *config.Config
	client             *relay.Client
	win                *wui.Window
	txtServer          *wui.EditLine
	txtSecret          *wui.EditLine
	chkAutostart       *wui.CheckBox
	lblStatus          *wui.Label
	onAutostartChanged func(bool)
	isShown            bool
}

func NewSettingsWindow(cfg *config.Config, client *relay.Client) *SettingsWindow {
	sw := &SettingsWindow{
		cfg:    cfg,
		client: client,
	}
	sw.initUI()
	return sw
}

func (s *SettingsWindow) initUI() {
	font, _ := wui.NewFont(wui.FontDesc{Name: "Segoe UI", Height: -13})
	fontBold, _ := wui.NewFont(wui.FontDesc{Name: "Segoe UI", Height: -13, Bold: true})

	win := wui.NewWindow()
	win.SetTitle("Deskrift — Настройки")
	win.SetInnerSize(420, 294)
	win.SetFont(font)
	win.SetResizable(false)
	win.SetHasMaxButton(false)

	lblHeader := wui.NewLabel()
	lblHeader.SetText("Параметры подключения")
	lblHeader.SetFont(fontBold)
	lblHeader.SetBounds(24, 18, 370, 22)
	win.Add(lblHeader)

	lblStatus := wui.NewLabel()
	lblStatus.SetText("Статус: " + s.client.GetStatus())
	lblStatus.SetBounds(24, 44, 370, 20)
	win.Add(lblStatus)
	s.lblStatus = lblStatus

	lblServer := wui.NewLabel()
	lblServer.SetText("Адрес сервера (Server URL):")
	lblServer.SetBounds(24, 76, 370, 18)
	win.Add(lblServer)

	txtServer := wui.NewEditLine()
	txtServer.SetBounds(24, 98, 370, 24)
	txtServer.SetText(s.cfg.ServerURL)
	win.Add(txtServer)
	s.txtServer = txtServer

	lblSecret := wui.NewLabel()
	lblSecret.SetText("Ключ доступа (PC Secret):")
	lblSecret.SetBounds(24, 134, 370, 18)
	win.Add(lblSecret)

	txtSecret := wui.NewEditLine()
	txtSecret.SetBounds(24, 156, 370, 24)
	txtSecret.SetText(s.cfg.PCSecret)
	txtSecret.SetIsPassword(true)
	win.Add(txtSecret)
	s.txtSecret = txtSecret

	chkAutostart := wui.NewCheckBox()
	chkAutostart.SetBounds(24, 194, 370, 22)
	chkAutostart.SetText("Запускать вместе с Windows (автозапуск)")
	chkAutostart.SetChecked(s.cfg.Autostart)
	win.Add(chkAutostart)
	s.chkAutostart = chkAutostart

	btnSave := wui.NewButton()
	btnSave.SetText("Сохранить")
	btnSave.SetBounds(160, 240, 110, 30)
	btnSave.SetOnClick(func() {
		s.save()
	})
	win.Add(btnSave)

	btnHide := wui.NewButton()
	btnHide.SetText("Свернуть в трей")
	btnHide.SetBounds(280, 240, 114, 30)
	btnHide.SetOnClick(func() {
		s.Hide()
	})
	win.Add(btnHide)

	win.SetOnCanClose(func() bool {
		s.Hide()
		return false
	})

	s.win = win
}

func (s *SettingsWindow) SetOnAutostartChanged(cb func(bool)) {
	s.mu.Lock()
	s.onAutostartChanged = cb
	s.mu.Unlock()
}

func (s *SettingsWindow) SetAutostartChecked(enabled bool) {
	if s.chkAutostart != nil {
		s.chkAutostart.SetChecked(enabled)
	}
}

func (s *SettingsWindow) save() {
	server := strings.TrimSpace(s.txtServer.Text())
	secret := strings.TrimSpace(s.txtSecret.Text())

	if server != "" && !strings.HasPrefix(server, "ws://") && !strings.HasPrefix(server, "wss://") {
		server = "wss://" + server
		s.txtServer.SetText(server)
	}

	autostart := s.chkAutostart.Checked()

	var autostartErr error
	if autostart {
		if !config.IsAutostartSyncedForCurrentExe() {
			autostartErr = config.SetAutostart(true)
		}
	} else {
		autostartErr = config.SetAutostart(false)
	}

	if autostartErr != nil {
		actual := config.IsAutostartEnabled()
		s.cfg.ServerURL = server
		s.cfg.PCSecret = secret
		s.cfg.Autostart = actual
		s.SetAutostartChecked(actual)
		_ = s.cfg.Save()

		cfgCopy := *s.cfg
		s.client.UpdateConfig(&cfgCopy)
		s.notifyAutostartChanged(actual)
		wui.MessageBox("Deskrift", "Не удалось изменить автозапуск: "+autostartErr.Error())
		return
	}

	s.cfg.ServerURL = server
	s.cfg.PCSecret = secret
	s.cfg.Autostart = autostart

	_ = s.cfg.Save()
	s.notifyAutostartChanged(autostart)

	cfgCopy := *s.cfg
	s.client.UpdateConfig(&cfgCopy)
	wui.MessageBox("Deskrift", "Настройки сохранены")
	s.Hide()
}

func (s *SettingsWindow) notifyAutostartChanged(enabled bool) {
	s.mu.Lock()
	cb := s.onAutostartChanged
	s.mu.Unlock()
	if cb != nil {
		cb(enabled)
	}
}

func (s *SettingsWindow) UpdateStatus(status string) {
	s.mu.Lock()
	lbl := s.lblStatus
	s.mu.Unlock()
	if lbl != nil {
		lbl.SetText("Статус: " + status)
	}
}

func (s *SettingsWindow) Show() {
	s.mu.Lock()
	if !s.isShown {
		s.isShown = true
		s.mu.Unlock()
		go func() {
			_ = s.win.Show()
			s.mu.Lock()
			s.isShown = false
			s.mu.Unlock()
		}()
		return
	}
	s.mu.Unlock()

	if s.win != nil && s.win.Handle() != 0 {
		procShowWindow.Call(s.win.Handle(), uintptr(swShow))
		procSetForegroundWindow.Call(s.win.Handle())
	}
}

func (s *SettingsWindow) Hide() {
	if s.win != nil && s.win.Handle() != 0 {
		procShowWindow.Call(s.win.Handle(), uintptr(swHide))
	}
}
