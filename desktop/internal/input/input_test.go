package input

import (
	"runtime"
	"testing"
	"time"
	"unsafe"

	"deskrift/internal/monitor"
)

func TestWinInputStructSizes(t *testing.T) {
	if runtime.GOARCH == "amd64" {
		if got := unsafe.Sizeof(winMouseInput{}); got != 40 {
			t.Fatalf("winMouseInput size = %d, want 40", got)
		}
		if got := unsafe.Sizeof(winKeybdInput{}); got != 40 {
			t.Fatalf("winKeybdInput size = %d, want 40", got)
		}
	}
}

func TestResolveKey(t *testing.T) {
	cases := []struct {
		code     string
		fallback int
		wantVK   uint16
		wantExt  bool
	}{
		{"Minus", 173, 0xBD, false},
		{"Semicolon", 59, 0xBA, false},
		{"Delete", 46, 0x2E, true},
		{"ControlRight", 17, 0xA3, true},
		{"AltRight", 18, 0xA5, true},
		{"MetaLeft", 91, 0x5B, true},
		{"NumpadEnter", 13, 0x0D, true},
		{"", 0x25, 0x25, true},
	}

	for _, tc := range cases {
		vk, ext := resolveKey(tc.code, tc.fallback)
		if vk != tc.wantVK || ext != tc.wantExt {
			t.Errorf("resolveKey(%q, %d) = (%#x, %v), want (%#x, %v)",
				tc.code, tc.fallback, vk, ext, tc.wantVK, tc.wantExt)
		}
	}
}

func TestMouseCoordinateScalingAndBlurRelease(t *testing.T) {
	h := New()
	h.SetMonitor(monitor.Monitor{
		Index:  1,
		Left:   -2560,
		Top:    0,
		Width:  2560,
		Height: 1440,
	})

	x, y := 640, 360
	h.HandleEvent(&InputEvent{
		Type: "mousemove",
		X:    &x,
		Y:    &y,
		SW:   1280,
		SH:   720,
	})

	h.mu.Lock()
	gotX, gotY := h.lastX, h.lastY
	h.mu.Unlock()
	if gotX != -1280 || gotY != 720 {
		t.Fatalf("scaled coords = (%d, %d), want (-1280, 720)", gotX, gotY)
	}

	// Blur release without X/Y must not teleport cursor to (0, 0)
	h.HandleEvent(&InputEvent{
		Type:   "mouseup",
		Button: "left",
	})
	h.mu.Lock()
	afterX, afterY := h.lastX, h.lastY
	h.mu.Unlock()
	if afterX != -1280 || afterY != 720 {
		t.Fatalf("mouseup without coords changed cursor to (%d, %d)", afterX, afterY)
	}
}

func TestMouseClickMinHoldAndMoveFlag(t *testing.T) {
	h := New()
	h.SetMonitor(monitor.Monitor{Width: 1920, Height: 1080})
	if !h.mouseMove(500, 500, 1920, 1080) {
		t.Fatalf("expected initial mouseMove to report moved=true")
	}
	if h.mouseMove(500, 500, 1920, 1080) {
		t.Fatalf("expected repeated mouseMove at same coords to report moved=false")
	}

	t0 := time.Now()
	h.recordMouseDown("left")
	h.ensureMinClickHold("left")
	if elapsed := time.Since(t0); elapsed < 12*time.Millisecond {
		t.Fatalf("expected ensureMinClickHold to enforce click pulse width, got %v", elapsed)
	}
}

func TestToVirtualDesktopCoord(t *testing.T) {
	if got := toVirtualDesktopCoord(100, 0, 1); got != 0 {
		t.Fatalf("span=1 gave %d, want 0", got)
	}
	if got := toVirtualDesktopCoord(-5000, -2560, 4480); got != toVirtualDesktopCoord(-2560, -2560, 4480) {
		t.Fatalf("below-origin clamp mismatch: got %d", got)
	}
	if got := toVirtualDesktopCoord(5000, -2560, 4480); got != toVirtualDesktopCoord(-2560+4479, -2560, 4480) {
		t.Fatalf("above-span clamp mismatch: got %d", got)
	}

	cases := []struct {
		origin int
		span   int
		rels   []int
	}{
		{0, 1920, []int{0, 1, 960, 1919}},
		{-2560, 4480, []int{0, 1, 2240, 4479}},
	}
	for _, tc := range cases {
		for _, rel := range tc.rels {
			coord := toVirtualDesktopCoord(tc.origin+rel, tc.origin, tc.span)
			if coord < 0 || coord > 65535 {
				t.Fatalf("coord out of [0, 65535]: %d", coord)
			}
			// Windows maps [0, 65535] back to [0, span-1] via floor(coord * span / 65536).
			if back := (int(coord) * tc.span) / 65536; back != rel {
				t.Fatalf("round-trip mismatch for origin=%d span=%d rel=%d: coord=%d back=%d",
					tc.origin, tc.span, rel, coord, back)
			}
		}
	}
}
