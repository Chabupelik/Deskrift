package monitor

import (
	"sort"
	"syscall"
	"unsafe"
)

var (
	user32                       = syscall.NewLazyDLL("user32.dll")
	shcore                       = syscall.NewLazyDLL("shcore.dll")
	procEnumDisplayMonitors      = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfo           = user32.NewProc("GetMonitorInfoW")
	procSetProcessDpiAwareness   = shcore.NewProc("SetProcessDpiAwareness")
	procSetProcessDpiAwarenessCx = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware       = user32.NewProc("SetProcessDPIAware")
)

type rect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type monitorInfoEx struct {
	CbSize    uint32
	RcMonitor rect
	RcWork    rect
	DwFlags   uint32
	SzDevice  [32]uint16
}

type Monitor struct {
	Index   int
	Left    int
	Top     int
	Right   int
	Bottom  int
	Width   int
	Height  int
	Primary bool
}

// EnableDPIAwareness configures Per-Monitor DPI Awareness V2 so that monitor
// bounds, cursor coordinates, and GDI fallback match physical pixels captured by ddagrab.
func EnableDPIAwareness() {
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (DPI_AWARENESS_CONTEXT)-4
	const dpiContextPerMonitorAwareV2 = ^uintptr(3)
	if err := procSetProcessDpiAwarenessCx.Find(); err == nil {
		if ret, _, _ := procSetProcessDpiAwarenessCx.Call(dpiContextPerMonitorAwareV2); ret != 0 {
			return
		}
	}
	// Fallback: PROCESS_PER_MONITOR_DPI_AWARE = 2
	if err := procSetProcessDpiAwareness.Find(); err == nil {
		if ret, _, _ := procSetProcessDpiAwareness.Call(2); ret == 0 {
			return
		}
	}
	if err := procSetProcessDPIAware.Find(); err == nil {
		_, _, _ = procSetProcessDPIAware.Call()
	}
}

func GetAllMonitors() []Monitor {
	var monitors []Monitor
	cb := syscall.NewCallback(func(hMonitor, hdcMonitor, lprcMonitor, dwData uintptr) uintptr {
		var mi monitorInfoEx
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		ret, _, _ := procGetMonitorInfo.Call(hMonitor, uintptr(unsafe.Pointer(&mi)))
		if ret != 0 {
			left := int(mi.RcMonitor.Left)
			top := int(mi.RcMonitor.Top)
			right := int(mi.RcMonitor.Right)
			bottom := int(mi.RcMonitor.Bottom)
			isPrimary := (mi.DwFlags & 1) != 0
			monitors = append(monitors, Monitor{
				Left:    left,
				Top:     top,
				Right:   right,
				Bottom:  bottom,
				Width:   right - left,
				Height:  bottom - top,
				Primary: isPrimary,
			})
		}
		return 1
	})
	_, _, _ = procEnumDisplayMonitors.Call(0, 0, cb, 0)
	if len(monitors) == 0 {
		monitors = append(monitors, Monitor{
			Index:   0,
			Left:    0,
			Top:     0,
			Right:   1920,
			Bottom:  1080,
			Width:   1920,
			Height:  1080,
			Primary: true,
		})
		return monitors
	}

	// Put primary monitor first to align with DXGI output_idx=0 on typical Windows setups,
	// then sort secondary monitors deterministically left-to-right, top-to-bottom.
	sort.SliceStable(monitors, func(i, j int) bool {
		if monitors[i].Primary != monitors[j].Primary {
			return monitors[i].Primary
		}
		if monitors[i].Left != monitors[j].Left {
			return monitors[i].Left < monitors[j].Left
		}
		return monitors[i].Top < monitors[j].Top
	})
	for i := range monitors {
		monitors[i].Index = i
	}
	return monitors
}
