//go:build windows

package encoder

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func TestNativeABILayout(t *testing.T) {
	if got := unsafe.Sizeof(nativeConfig{}); got != 40 {
		t.Fatalf("nativeConfig size mismatch: got %d, want 40", got)
	}
	if got := unsafe.Sizeof(nativeFrameInfo{}); got != 64 {
		t.Fatalf("nativeFrameInfo size mismatch: got %d, want 64", got)
	}
}

func TestEmbeddedDLLLoadsWithoutPATH(t *testing.T) {
	t.Setenv("PATH", "")
	if len(embeddedMediaDLL) < 100*1024 {
		t.Fatalf("embeddedMediaDLL unexpectedly small: %d bytes", len(embeddedMediaDLL))
	}
	if err := ensureMediaDLL(); err != nil {
		t.Fatalf("ensureMediaDLL failed without PATH: %v", err)
	}
	if procSessCreate == nil || procSessNext == nil || procSessDestroy == nil {
		t.Fatalf("expected all native procs resolved")
	}
}

func TestNativeEncoderCaptureAndIDR(t *testing.T) {
	t.Setenv("PATH", "")
	enc := New()
	defer enc.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := enc.StartWithContext(ctx, "medium", 0, 0, 0, 0, 0); err != nil {
		// Non-interactive service/CI sessions without an attached desktop station deny DXGI and/or BitBlt.
		msg := err.Error()
		if strings.Contains(msg, "err=5") ||
			strings.Contains(msg, "err=6") ||
			strings.Contains(msg, "E_ACCESSDENIED") ||
			strings.Contains(msg, "0x80070005") ||
			strings.Contains(msg, "0x887a0004") ||
			strings.Contains(msg, "GetDC(NULL) failed") ||
			strings.Contains(msg, "Invalid GDI capture dimensions") {
			t.Skipf("non-interactive desktop session cannot capture screen: %v", err)
		}
		t.Fatalf("StartWithContext failed: %v", err)
	}

	if !enc.IsRunning() {
		t.Fatalf("expected IsRunning() == true after start")
	}
	gen := enc.CurrentGen()
	if gen == 0 {
		t.Fatalf("expected non-zero generation")
	}

	f0, err := enc.NextFrame()
	if err != nil {
		if strings.Contains(err.Error(), "err=5") || strings.Contains(err.Error(), "ACCESS") {
			t.Skipf("capture blocked in non-interactive session: %v", err)
		}
		t.Fatalf("NextFrame frame 0 failed: %v", err)
	}
	if !f0.IsKey {
		t.Fatalf("expected frame 0 to be an IDR keyframe")
	}
	if !strings.HasPrefix(f0.Codec, "avc1.") {
		t.Fatalf("expected avc1 codec string, got %q", f0.Codec)
	}
	if f0.Width < 16 || f0.Height < 16 {
		t.Fatalf("invalid frame dimensions %dx%d", f0.Width, f0.Height)
	}
	if !bytes.HasPrefix(f0.Data, []byte{0, 0, 0, 1}) && !bytes.HasPrefix(f0.Data, []byte{0, 0, 1}) {
		t.Fatalf("frame 0 does not start with Annex B start code: %x", f0.Data[:min(len(f0.Data), 8)])
	}

	// Request an immediate IDR even if the desktop is static/idle.
	enc.RequestIDR()
	fIDR, err := enc.NextFrame()
	if err != nil {
		t.Fatalf("NextFrame after RequestIDR failed: %v", err)
	}
	if !fIDR.IsKey {
		// One delta frame may have raced immediately before force_idr took effect; check next frame.
		enc.RequestIDR()
		fIDR, err = enc.NextFrame()
		if err != nil {
			t.Fatalf("NextFrame retry after RequestIDR failed: %v", err)
		}
		if !fIDR.IsKey {
			t.Fatalf("expected keyframe after RequestIDR")
		}
	}

	enc.StopIfGen(gen)
	if enc.IsRunning() {
		t.Fatalf("expected IsRunning() == false after StopIfGen")
	}
}
