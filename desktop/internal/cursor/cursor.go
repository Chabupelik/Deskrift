package cursor

import (
	"syscall"
	"unsafe"
)

var (
	user32            = syscall.NewLazyDLL("user32.dll")
	procGetCursorInfo = user32.NewProc("GetCursorInfo")
	procGetCursorPos  = user32.NewProc("GetCursorPos")
	procLoadCursorW   = user32.NewProc("LoadCursorW")
)

const (
	cursorShowing    = 0x00000001
	cursorSuppressed = 0x00000002

	idcArrow       = 32512
	idcIBeam       = 32513
	idcWait        = 32514
	idcCross       = 32515
	idcUpArrow     = 32516
	idcSizeNWSE    = 32642
	idcSizeNESW    = 32643
	idcSizeWE      = 32644
	idcSizeNS      = 32645
	idcSizeAll     = 32646
	idcNo          = 32648
	idcHand        = 32649
	idcAppStarting = 32650
	idcHelp        = 32651
)

type cursorInfo struct {
	cbSize  uint32
	flags   uint32
	hCursor uintptr
	ptX     int32
	ptY     int32
}

type winPoint struct {
	x int32
	y int32
}

type State struct {
	CSS     string
	X       int32
	Y       int32
	Visible bool
}

var stdCursors map[uintptr]string

func init() {
	stdCursors = make(map[uintptr]string)
	pairs := []struct {
		id  uintptr
		css string
	}{
		{idcArrow, "default"},
		{idcIBeam, "text"},
		{idcWait, "wait"},
		{idcCross, "crosshair"},
		{idcUpArrow, "default"},
		{idcSizeNWSE, "nwse-resize"},
		{idcSizeNESW, "nesw-resize"},
		{idcSizeWE, "ew-resize"},
		{idcSizeNS, "ns-resize"},
		{idcSizeAll, "move"},
		{idcNo, "not-allowed"},
		{idcHand, "pointer"},
		{idcAppStarting, "progress"},
		{idcHelp, "help"},
	}
	for _, p := range pairs {
		h, _, _ := procLoadCursorW.Call(0, p.id)
		if h != 0 {
			stdCursors[h] = p.css
		}
	}
}

func stateFromInfo(info cursorInfo, lookup func(uintptr) (string, bool)) State {
	if info.flags&cursorShowing != 0 || info.flags&cursorSuppressed != 0 {
		css := "default"
		if info.hCursor != 0 && lookup != nil {
			if found, ok := lookup(info.hCursor); ok {
				css = found
			}
		}
		return State{
			CSS:     css,
			X:       info.ptX,
			Y:       info.ptY,
			Visible: true,
		}
	}
	return State{
		CSS:     "none",
		X:       info.ptX,
		Y:       info.ptY,
		Visible: false,
	}
}

// GetState returns the current system cursor CSS name, visibility, and physical coordinates.
func GetState() State {
	var info cursorInfo
	info.cbSize = uint32(unsafe.Sizeof(info))
	ret, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&info)))
	if ret == 0 {
		var pt winPoint
		if ok, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); ok != 0 {
			return State{CSS: "default", X: pt.x, Y: pt.y, Visible: true}
		}
		return State{CSS: "default", Visible: true}
	}
	return stateFromInfo(info, func(h uintptr) (string, bool) {
		css, ok := stdCursors[h]
		return css, ok
	})
}

// GetCSS returns the CSS cursor name for the current system cursor.
func GetCSS() string {
	return GetState().CSS
}
