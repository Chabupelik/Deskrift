package input

import (
	"encoding/json"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"deskrift/internal/monitor"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procSetCursorPos     = user32.NewProc("SetCursorPos")
	procSendInput        = user32.NewProc("SendInput")
	procGetSystemMetrics = user32.NewProc("GetSystemMetrics")
	procMapVirtualKey    = user32.NewProc("MapVirtualKeyW")
	procOpenClipboard    = user32.NewProc("OpenClipboard")
	procCloseClipboard   = user32.NewProc("CloseClipboard")
	procEmptyClipboard   = user32.NewProc("EmptyClipboard")
	procSetClipboardData = user32.NewProc("SetClipboardData")

	procGlobalAlloc   = kernel32.NewProc("GlobalAlloc")
	procGlobalFree    = kernel32.NewProc("GlobalFree")
	procGlobalLock    = kernel32.NewProc("GlobalLock")
	procGlobalUnlock  = kernel32.NewProc("GlobalUnlock")
	procRtlMoveMemory = kernel32.NewProc("RtlMoveMemory")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseeventfMove        = 0x0001
	mouseeventfLeftdown    = 0x0002
	mouseeventfLeftup      = 0x0004
	mouseeventfRightdown   = 0x0008
	mouseeventfRightup     = 0x0010
	mouseeventfMiddledown  = 0x0020
	mouseeventfMiddleup    = 0x0040
	mouseeventfWheel       = 0x0800
	mouseeventfHWheel      = 0x1000
	mouseeventfVirtualDesk = 0x4000
	mouseeventfAbsolute    = 0x8000

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79

	keyeventfExtendedkey = 0x0001
	keyeventfKeyup       = 0x0002

	gmemMoveable = 0x0002
	cfUnicode    = 13

	vkLShift   = 0xA0
	vkRShift   = 0xA1
	vkLControl = 0xA2
	vkRControl = 0xA3
	vkLMenu    = 0xA4
	vkRMenu    = 0xA5
	vkLWin     = 0x5B
	vkRWin     = 0x5C
	vkV        = 0x56
)

type mouseInput struct {
	dx          int32
	dy          int32
	mouseData   uint32
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

type winMouseInput struct {
	inputType uint32
	mi        mouseInput
}

type keybdInput struct {
	wVk         uint16
	wScan       uint16
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

type winKeybdInput struct {
	inputType uint32
	ki        keybdInput
	_         [8]byte // pad to sizeof(INPUT) = 40 bytes on amd64
}

type keySpec struct {
	vk       uint16
	extended bool
}

var codeMap = map[string]keySpec{
	"Backspace":      {0x08, false},
	"Tab":            {0x09, false},
	"Enter":          {0x0D, false},
	"NumpadEnter":    {0x0D, true},
	"ShiftLeft":      {vkLShift, false},
	"ShiftRight":     {vkRShift, false},
	"ControlLeft":    {vkLControl, false},
	"ControlRight":   {vkRControl, true},
	"AltLeft":        {vkLMenu, false},
	"AltRight":       {vkRMenu, true},
	"Pause":          {0x13, false},
	"CapsLock":       {0x14, false},
	"Escape":         {0x1B, false},
	"Space":          {0x20, false},
	"PageUp":         {0x21, true},
	"PageDown":       {0x22, true},
	"End":            {0x23, true},
	"Home":           {0x24, true},
	"ArrowLeft":      {0x25, true},
	"ArrowUp":        {0x26, true},
	"ArrowRight":     {0x27, true},
	"ArrowDown":      {0x28, true},
	"PrintScreen":    {0x2C, true},
	"Insert":         {0x2D, true},
	"Delete":         {0x2E, true},
	"Digit0":         {0x30, false},
	"Digit1":         {0x31, false},
	"Digit2":         {0x32, false},
	"Digit3":         {0x33, false},
	"Digit4":         {0x34, false},
	"Digit5":         {0x35, false},
	"Digit6":         {0x36, false},
	"Digit7":         {0x37, false},
	"Digit8":         {0x38, false},
	"Digit9":         {0x39, false},
	"KeyA":           {0x41, false},
	"KeyB":           {0x42, false},
	"KeyC":           {0x43, false},
	"KeyD":           {0x44, false},
	"KeyE":           {0x45, false},
	"KeyF":           {0x46, false},
	"KeyG":           {0x47, false},
	"KeyH":           {0x48, false},
	"KeyI":           {0x49, false},
	"KeyJ":           {0x4A, false},
	"KeyK":           {0x4B, false},
	"KeyL":           {0x4C, false},
	"KeyM":           {0x4D, false},
	"KeyN":           {0x4E, false},
	"KeyO":           {0x4F, false},
	"KeyP":           {0x50, false},
	"KeyQ":           {0x51, false},
	"KeyR":           {0x52, false},
	"KeyS":           {0x53, false},
	"KeyT":           {0x54, false},
	"KeyU":           {0x55, false},
	"KeyV":           {0x56, false},
	"KeyW":           {0x57, false},
	"KeyX":           {0x58, false},
	"KeyY":           {0x59, false},
	"KeyZ":           {0x5A, false},
	"MetaLeft":       {vkLWin, true},
	"OSLeft":         {vkLWin, true},
	"MetaRight":      {vkRWin, true},
	"OSRight":        {vkRWin, true},
	"ContextMenu":    {0x5D, true},
	"Numpad0":        {0x60, false},
	"Numpad1":        {0x61, false},
	"Numpad2":        {0x62, false},
	"Numpad3":        {0x63, false},
	"Numpad4":        {0x64, false},
	"Numpad5":        {0x65, false},
	"Numpad6":        {0x66, false},
	"Numpad7":        {0x67, false},
	"Numpad8":        {0x68, false},
	"Numpad9":        {0x69, false},
	"NumpadMultiply": {0x6A, false},
	"NumpadAdd":      {0x6B, false},
	"NumpadSubtract": {0x6D, false},
	"NumpadDecimal":  {0x6E, false},
	"NumpadDivide":   {0x6F, true},
	"F1":             {0x70, false},
	"F2":             {0x71, false},
	"F3":             {0x72, false},
	"F4":             {0x73, false},
	"F5":             {0x74, false},
	"F6":             {0x75, false},
	"F7":             {0x76, false},
	"F8":             {0x77, false},
	"F9":             {0x78, false},
	"F10":            {0x79, false},
	"F11":            {0x7A, false},
	"F12":            {0x7B, false},
	"NumLock":        {0x90, true},
	"ScrollLock":     {0x91, false},
	"Semicolon":      {0xBA, false},
	"Equal":          {0xBB, false},
	"Comma":          {0xBC, false},
	"Minus":          {0xBD, false},
	"Period":         {0xBE, false},
	"Slash":          {0xBF, false},
	"Backquote":      {0xC0, false},
	"BracketLeft":    {0xDB, false},
	"Backslash":      {0xDC, false},
	"BracketRight":   {0xDD, false},
	"Quote":          {0xDE, false},
	"IntlBackslash":  {0xE2, false},
}

type InputEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index,omitempty"`
	ID      uint32 `json:"id,omitempty"`
	Q       int    `json:"q,omitempty"`
	Quality string `json:"quality,omitempty"`
	FPS     int    `json:"fps,omitempty"`
	X       *int   `json:"x,omitempty"`
	Y       *int   `json:"y,omitempty"`
	SW      int    `json:"sw,omitempty"`
	SH      int    `json:"sh,omitempty"`
	Button  string `json:"button,omitempty"`
	Key     int    `json:"key,omitempty"`
	Code    string `json:"code,omitempty"`
	Delta   int    `json:"delta,omitempty"`
	DeltaX  int    `json:"deltaX,omitempty"`
	Text    string `json:"text,omitempty"`
}

const minClickHoldDuration = 16 * time.Millisecond

type Handler struct {
	mu             sync.Mutex
	lastX          int
	lastY          int
	lastDownAt     map[string]time.Time
	currentMonitor monitor.Monitor
}

func New() *Handler {
	return &Handler{
		lastX:      -1,
		lastY:      -1,
		lastDownAt: make(map[string]time.Time, 3),
	}
}

func (h *Handler) SetMonitor(m monitor.Monitor) {
	h.mu.Lock()
	h.currentMonitor = m
	h.lastX = -1
	h.lastY = -1
	h.mu.Unlock()
}

func (h *Handler) Handle(data []byte) {
	var event InputEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return
	}
	h.HandleEvent(&event)
}

func (h *Handler) HandleEvent(event *InputEvent) {
	switch event.Type {
	case "mousemove":
		if event.X != nil && event.Y != nil {
			h.mouseMove(*event.X, *event.Y, event.SW, event.SH)
		}
	case "mousedown":
		moved := false
		if event.X != nil && event.Y != nil {
			moved = h.mouseMove(*event.X, *event.Y, event.SW, event.SH)
		}
		if moved {
			// Give target window hover/hit-test a brief beat when cursor jumped cleanly on click.
			time.Sleep(2 * time.Millisecond)
		}
		h.recordMouseDown(event.Button)
		h.mouseClick(event.Button, true)
	case "mouseup":
		// Only move cursor if coordinates were actually sent (blur releases omit X/Y).
		if event.X != nil && event.Y != nil {
			h.mouseMove(*event.X, *event.Y, event.SW, event.SH)
		}
		h.ensureMinClickHold(event.Button)
		h.mouseClick(event.Button, false)
	case "wheel":
		if event.Delta != 0 {
			h.mouseWheel(mouseeventfWheel, event.Delta)
		}
		if event.DeltaX != 0 {
			h.mouseWheel(mouseeventfHWheel, event.DeltaX)
		}
	case "keydown":
		h.keyEvent(event.Code, event.Key, true)
	case "keyup":
		h.keyEvent(event.Code, event.Key, false)
	case "clipboard":
		if event.Text != "" {
			text := event.Text
			go h.pasteText(text)
		}
	}
}

func (h *Handler) recordMouseDown(button string) {
	h.mu.Lock()
	if h.lastDownAt == nil {
		h.lastDownAt = make(map[string]time.Time, 3)
	}
	h.lastDownAt[button] = time.Now()
	h.mu.Unlock()
}

func (h *Handler) ensureMinClickHold(button string) {
	h.mu.Lock()
	downAt, ok := h.lastDownAt[button]
	if ok {
		delete(h.lastDownAt, button)
	}
	h.mu.Unlock()
	if !ok {
		return
	}
	if elapsed := time.Since(downAt); elapsed < minClickHoldDuration {
		time.Sleep(minClickHoldDuration - elapsed)
	}
}

func (h *Handler) mouseMove(x, y, srcW, srcH int) bool {
	h.mu.Lock()
	mon := h.currentMonitor
	if mon.Width <= 0 {
		mon.Width = 1920
	}
	if mon.Height <= 0 {
		mon.Height = 1080
	}
	if srcW <= 0 {
		srcW = 1920
	}
	if srcH <= 0 {
		srcH = 1080
	}

	scaledX := (x*mon.Width + srcW/2) / srcW
	scaledY := (y*mon.Height + srcH/2) / srcH

	realX := mon.Left + scaledX
	realY := mon.Top + scaledY

	maxX := mon.Left + mon.Width - 1
	maxY := mon.Top + mon.Height - 1
	if realX < mon.Left {
		realX = mon.Left
	} else if realX > maxX {
		realX = maxX
	}
	if realY < mon.Top {
		realY = mon.Top
	} else if realY > maxY {
		realY = maxY
	}

	if h.lastX == realX && h.lastY == realY {
		h.mu.Unlock()
		return false
	}
	h.lastX = realX
	h.lastY = realY
	h.mu.Unlock()

	sendMouseMove(realX, realY)
	return true
}

func toVirtualDesktopCoord(val, origin, span int) int32 {
	if span <= 1 {
		return 0
	}
	rel := val - origin
	if rel < 0 {
		rel = 0
	} else if rel >= span {
		rel = span - 1
	}
	coord := (rel*65536 + 32768) / span
	if coord < 0 {
		coord = 0
	} else if coord > 65535 {
		coord = 65535
	}
	return int32(coord)
}

func sendMouseMove(realX, realY int) {
	vx, _, _ := procGetSystemMetrics.Call(smXVirtualScreen)
	vy, _, _ := procGetSystemMetrics.Call(smYVirtualScreen)
	vw, _, _ := procGetSystemMetrics.Call(smCXVirtualScreen)
	vh, _, _ := procGetSystemMetrics.Call(smCYVirtualScreen)

	if int(int32(vw)) > 0 && int(int32(vh)) > 0 {
		inp := winMouseInput{
			inputType: inputMouse,
			mi: mouseInput{
				dx:      toVirtualDesktopCoord(realX, int(int32(vx)), int(int32(vw))),
				dy:      toVirtualDesktopCoord(realY, int(int32(vy)), int(int32(vh))),
				dwFlags: mouseeventfMove | mouseeventfAbsolute | mouseeventfVirtualDesk,
			},
		}
		_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
	}
	_, _, _ = procSetCursorPos.Call(uintptr(realX), uintptr(realY))
}

func sendMouseInput(flags uint32, mouseData uint32) {
	inp := winMouseInput{
		inputType: inputMouse,
		mi: mouseInput{
			dwFlags:   flags,
			mouseData: mouseData,
		},
	}
	_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
}

func (h *Handler) mouseClick(button string, down bool) {
	var flags uint32
	switch button {
	case "left":
		if down {
			flags = mouseeventfLeftdown
		} else {
			flags = mouseeventfLeftup
		}
	case "right":
		if down {
			flags = mouseeventfRightdown
		} else {
			flags = mouseeventfRightup
		}
	case "middle":
		if down {
			flags = mouseeventfMiddledown
		} else {
			flags = mouseeventfMiddleup
		}
	default:
		return
	}
	sendMouseInput(flags, 0)
}

func (h *Handler) mouseWheel(flags uint32, delta int) {
	sendMouseInput(flags, uint32(int32(delta)))
}

func isExtendedVK(vk uint16) bool {
	if vk >= 0x21 && vk <= 0x28 {
		return true
	}
	switch vk {
	case 0x2C, 0x2D, 0x2E, vkLWin, vkRWin, 0x5D, 0x6F, 0x90, vkRControl, vkRMenu:
		return true
	}
	return false
}

func resolveKey(code string, fallbackVK int) (uint16, bool) {
	if code != "" {
		if spec, ok := codeMap[code]; ok {
			return spec.vk, spec.extended
		}
	}
	if fallbackVK <= 0 || fallbackVK > 0xFFFF {
		return 0, false
	}
	vk := uint16(fallbackVK)
	return vk, isExtendedVK(vk)
}

func sendKeyVK(vk uint16, extended, down bool) {
	if vk == 0 {
		return
	}
	var flags uint32
	if extended {
		flags |= keyeventfExtendedkey
	}
	if !down {
		flags |= keyeventfKeyup
	}
	scanCode, _, _ := procMapVirtualKey.Call(uintptr(vk), 0)
	inp := winKeybdInput{
		inputType: inputKeyboard,
		ki: keybdInput{
			wVk:     vk,
			wScan:   uint16(scanCode),
			dwFlags: flags,
		},
	}
	_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
}

func (h *Handler) keyEvent(code string, vkCode int, down bool) {
	vk, extended := resolveKey(code, vkCode)
	sendKeyVK(vk, extended, down)
}

func (h *Handler) pasteText(text string) {
	u16, err := syscall.UTF16FromString(text)
	if err != nil || len(u16) == 0 {
		return
	}
	bytesCount := len(u16) * 2

	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(bytesCount))
	if hMem == 0 {
		return
	}

	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return
	}
	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u16[0])), uintptr(bytesCount))
	_, _, _ = procGlobalUnlock.Call(hMem)

	opened := false
	for i := 0; i < 5; i++ {
		ret, _, _ := procOpenClipboard.Call(0)
		if ret != 0 {
			opened = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !opened {
		_, _, _ = procGlobalFree.Call(hMem)
		return
	}

	_, _, _ = procEmptyClipboard.Call()
	res, _, _ := procSetClipboardData.Call(cfUnicode, hMem)
	_, _, _ = procCloseClipboard.Call()
	if res == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return
	}

	time.Sleep(10 * time.Millisecond)
	// Ensure Shift/Alt/Win are not stuck down from the Ctrl+Shift+V trigger shortcut
	sendKeyVK(vkLShift, false, false)
	sendKeyVK(vkRShift, false, false)
	sendKeyVK(vkLControl, false, true)
	sendKeyVK(vkV, false, true)
	sendKeyVK(vkV, false, false)
	sendKeyVK(vkLControl, false, false)
}
