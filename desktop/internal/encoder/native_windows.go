//go:build windows

package encoder

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

//go:embed deskrift_media.dll
var embeddedMediaDLL []byte

type nativeConfig struct {
	OutputIdx  int32
	Left       int32
	Top        int32
	Width      int32
	Height     int32
	ScaleWidth int32
	FPS        int32
	MaxBitrate int32
	MinBitrate int32
	GOP        int32
}

type nativeFrameInfo struct {
	Size    int32
	IsKey   int32
	Width   int32
	Height  int32
	Codec   [16]byte
	Backend [32]byte
}

var (
	dllOnce          sync.Once
	dllLoadErr       error
	mediaDLL         *windows.DLL
	procSessCreate   *windows.Proc
	procSessNext     *windows.Proc
	procSessDestroy  *windows.Proc
)

func ensureMediaDLL() error {
	dllOnce.Do(func() {
		sum := sha256.Sum256(embeddedMediaDLL)
		tag := hex.EncodeToString(sum[:8])
		fileName := "deskrift_media_" + tag + ".dll"

		dir := ""
		if appData := os.Getenv("APPDATA"); appData != "" {
			dir = filepath.Join(appData, "Deskrift")
		} else {
			dir = filepath.Join(os.TempDir(), "Deskrift")
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			dir = os.TempDir()
		}

		dllPath := filepath.Join(dir, fileName)
		if info, err := os.Stat(dllPath); err != nil || info.Size() != int64(len(embeddedMediaDLL)) {
			tmpPath := fmt.Sprintf("%s.%d.tmp", dllPath, os.Getpid())
			if err := os.WriteFile(tmpPath, embeddedMediaDLL, 0o755); err != nil {
				dllLoadErr = fmt.Errorf("write embedded media DLL: %w", err)
				return
			}
			if err := os.Rename(tmpPath, dllPath); err != nil {
				// Another instance may have written it concurrently.
				_ = os.Remove(tmpPath)
				if info2, statErr := os.Stat(dllPath); statErr != nil || info2.Size() != int64(len(embeddedMediaDLL)) {
					dllLoadErr = fmt.Errorf("install embedded media DLL: %w", err)
					return
				}
			}
		}

		cleanupOldDLLs(dir, fileName)

		d, err := windows.LoadDLL(dllPath)
		if err != nil {
			dllLoadErr = fmt.Errorf("load %s: %w", dllPath, err)
			return
		}
		cProc, err := d.FindProc("deskrift_session_create")
		if err != nil {
			dllLoadErr = fmt.Errorf("find deskrift_session_create: %w", err)
			return
		}
		nProc, err := d.FindProc("deskrift_session_next_frame")
		if err != nil {
			dllLoadErr = fmt.Errorf("find deskrift_session_next_frame: %w", err)
			return
		}
		dProc, err := d.FindProc("deskrift_session_destroy")
		if err != nil {
			dllLoadErr = fmt.Errorf("find deskrift_session_destroy: %w", err)
			return
		}
		mediaDLL = d
		procSessCreate = cProc
		procSessNext = nProc
		procSessDestroy = dProc
	})
	return dllLoadErr
}

func cleanupOldDLLs(dir, keepName string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if name != keepName && strings.HasPrefix(name, "deskrift_media_") && strings.HasSuffix(name, ".dll") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func cString(buf []byte) string {
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

type frameResult struct {
	frame *Frame
	err   error
}

type captureSession struct {
	gen          uint64
	ctx          context.Context
	cancel       context.CancelFunc
	forceIDR     atomic.Bool
	lastBeatNano atomic.Int64
	frameCh      chan frameResult
	doneCh       chan struct{}
}

// Encoder streams H.264 Annex B video frames directly via native DXGI/GDI + NVENC/OpenH264.
type Encoder struct {
	opMu   sync.Mutex // serializes Start* / Stop* lifecycle
	mu     sync.Mutex // protects active and gen reads/swaps
	active *captureSession
	gen    uint64
}

// New creates a new native video encoder.
func New() *Encoder {
	return &Encoder{}
}

// StartWithContext initializes and starts a native capture+encode session tied to ctx.
func (e *Encoder) StartWithContext(ctx context.Context, quality string, outputIdx, offsetX, offsetY, width, height int) error {
	return e.StartWithParams(ctx, quality, 0, outputIdx, offsetX, offsetY, width, height)
}

// StartWithParams initializes and starts a native capture+encode session with explicit quality and FPS override.
func (e *Encoder) StartWithParams(ctx context.Context, quality string, fps, outputIdx, offsetX, offsetY, width, height int) error {
	if err := ensureMediaDLL(); err != nil {
		return err
	}

	e.opMu.Lock()
	defer e.opMu.Unlock()

	e.stopLocked()

	p := ResolveProfileParams(quality, fps)
	cfg := nativeConfig{
		OutputIdx:  int32(outputIdx),
		Left:       int32(offsetX),
		Top:        int32(offsetY),
		Width:      int32(width),
		Height:     int32(height),
		ScaleWidth: int32(p.ScaleWidth),
		FPS:        int32(p.FPS),
		MaxBitrate: int32(p.MaxBitrate),
		MinBitrate: int32(p.MinBitrate),
		GOP:        int32(p.GOP),
	}

	if ctx == nil {
		ctx = context.Background()
	}
	sessCtx, cancel := context.WithCancel(ctx)

	e.mu.Lock()
	e.gen++
	gen := e.gen
	sess := &captureSession{
		gen:     gen,
		ctx:     sessCtx,
		cancel:  cancel,
		frameCh: make(chan frameResult),
		doneCh:  make(chan struct{}),
	}
	sess.lastBeatNano.Store(time.Now().UnixNano())
	e.mu.Unlock()

	initDone := make(chan error, 1)
	go runCaptureWorker(sess, cfg, initDone)

	select {
	case err := <-initDone:
		if err != nil {
			cancel()
			<-sess.doneCh
			return err
		}
	case <-ctx.Done():
		cancel()
		<-sess.doneCh
		return ctx.Err()
	}

	e.mu.Lock()
	e.active = sess
	e.mu.Unlock()
	log.Printf("[encoder] started native pipeline (%dx%d quality=%s fps=%d)", width, height, quality, p.FPS)
	return nil
}

// StartWithMonitor starts a native capture+encode session for the specified monitor.
func (e *Encoder) StartWithMonitor(quality string, outputIdx, offsetX, offsetY, width, height int) error {
	return e.StartWithContext(context.Background(), quality, outputIdx, offsetX, offsetY, width, height)
}

// Start starts capture on monitor 0 with default dimensions.
func (e *Encoder) Start(quality string) error {
	return e.StartWithMonitor(quality, 0, 0, 0, 0, 0)
}

func runCaptureWorker(sess *captureSession, cfg nativeConfig, initDone chan<- error) {
	// Pin D3D11 immediate context, DXGI duplication, and GDI handles to one OS thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(sess.doneCh)

	var errBuf [512]byte
	handle, _, _ := procSessCreate.Call(
		uintptr(unsafe.Pointer(&cfg)),
		uintptr(unsafe.Pointer(&errBuf[0])),
		uintptr(len(errBuf)),
	)
	if handle == 0 {
		msg := cString(errBuf[:])
		if msg == "" {
			msg = "deskrift_session_create failed"
		}
		initDone <- errors.New(msg)
		return
	}
	defer procSessDestroy.Call(handle)

	initDone <- nil

	// Reusable capture output buffer (grows dynamically if an IDR exceeds 4 MB).
	buf := make([]byte, 4*1024*1024)
	var info nativeFrameInfo
	loggedBackend := false

	for sess.ctx.Err() == nil {
		sess.lastBeatNano.Store(time.Now().UnixNano())

		var forceIDR int32
		if sess.forceIDR.Swap(false) {
			forceIDR = 1
		}

		rcRaw, _, _ := procSessNext.Call(
			handle,
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
			uintptr(25), // 25ms timeout keeps idle CPU near 0% and RequestIDR/Stop responsive
			uintptr(forceIDR),
			uintptr(unsafe.Pointer(&info)),
			uintptr(unsafe.Pointer(&errBuf[0])),
			uintptr(len(errBuf)),
		)
		rc := int32(rcRaw)
		sess.lastBeatNano.Store(time.Now().UnixNano())

		if rc == 0 {
			continue
		}
		if rc == -2 {
			needed := int(info.Size)
			if needed <= 0 || needed > 32*1024*1024 {
				sendFrameResult(sess, frameResult{err: fmt.Errorf("invalid frame size %d", needed)})
				return
			}
			buf = make([]byte, needed)
			// Immediately collect queued pending packet on retry (force_idr=0).
			rcRaw2, _, _ := procSessNext.Call(
				handle,
				uintptr(unsafe.Pointer(&buf[0])),
				uintptr(len(buf)),
				uintptr(0),
				uintptr(0),
				uintptr(unsafe.Pointer(&info)),
				uintptr(unsafe.Pointer(&errBuf[0])),
				uintptr(len(errBuf)),
			)
			rc = int32(rcRaw2)
			if rc <= 0 {
				msg := cString(errBuf[:])
				if msg == "" {
					msg = fmt.Sprintf("native encode retry error (%d)", rc)
				}
				sendFrameResult(sess, frameResult{err: errors.New(msg)})
				return
			}
		} else if rc < 0 {
			msg := cString(errBuf[:])
			if msg == "" {
				msg = fmt.Sprintf("native capture/encode error (%d)", rc)
			}
			sendFrameResult(sess, frameResult{err: errors.New(msg)})
			return
		}

		backend := cString(info.Backend[:])
		codec := cString(info.Codec[:])
		if !loggedBackend && backend != "" {
			loggedBackend = true
			log.Printf("[encoder] active native pipeline: %s (%dx%d codec=%s)", backend, info.Width, info.Height, codec)
		}

		payload := make([]byte, int(rc))
		copy(payload, buf[:int(rc)])

		frame := &Frame{
			IsKey:   info.IsKey != 0,
			Codec:   codec,
			Data:    payload,
			Width:   int(info.Width),
			Height:  int(info.Height),
			Backend: backend,
		}
		if !sendFrameResult(sess, frameResult{frame: frame}) {
			return
		}
	}
}

func sendFrameResult(sess *captureSession, res frameResult) bool {
	select {
	case sess.frameCh <- res:
		return true
	case <-sess.ctx.Done():
		return false
	}
}

// CurrentGen returns the monotonic generation ID of the active capture session.
func (e *Encoder) CurrentGen() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.gen
}

// MarkActiveCaptureStalled logs a capture stall on the matching generation.
func (e *Encoder) MarkActiveCaptureStalled(gen uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if gen == e.gen && e.active != nil {
		log.Printf("[encoder] capture stalled on generation %d; supervisor will restart session", gen)
	}
}

// RequestIDR triggers an immediate IDR keyframe on the running session without restarting capture.
func (e *Encoder) RequestIDR() {
	e.mu.Lock()
	sess := e.active
	e.mu.Unlock()
	if sess != nil {
		sess.forceIDR.Store(true)
	}
}

// NextFrame waits for the next changed/IDR frame or session error.
// Unlike polling pipes, unchanged static screens remain idle until pixels change or RequestIDR fires.
func (e *Encoder) NextFrame() (*Frame, error) {
	e.mu.Lock()
	sess := e.active
	e.mu.Unlock()
	if sess == nil {
		return nil, errors.New("encoder not started")
	}

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case res := <-sess.frameCh:
			return res.frame, res.err
		case <-sess.ctx.Done():
			return nil, errors.New("encoder stopped")
		case <-sess.doneCh:
			// Drain any error the worker just buffered or tried sending right before exiting.
			select {
			case res := <-sess.frameCh:
				return res.frame, res.err
			default:
				return nil, errors.New("encoder session ended")
			}
		case <-ticker.C:
			last := time.Unix(0, sess.lastBeatNano.Load())
			if time.Since(last) > 5*time.Second {
				return nil, errors.New("native capture worker unresponsive")
			}
		}
	}
}

// StopIfGen terminates the active capture session only if it matches gen.
func (e *Encoder) StopIfGen(gen uint64) {
	e.opMu.Lock()
	defer e.opMu.Unlock()

	e.mu.Lock()
	sess := e.active
	if sess == nil || sess.gen != gen {
		e.mu.Unlock()
		return
	}
	e.active = nil
	e.mu.Unlock()

	sess.cancel()
	select {
	case <-sess.doneCh:
	case <-time.After(1500 * time.Millisecond):
	}
}

// Stop terminates the active capture session cleanly and waits for resource teardown.
func (e *Encoder) Stop() {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	e.stopLocked()
}

func (e *Encoder) stopLocked() {
	e.mu.Lock()
	sess := e.active
	e.active = nil
	e.mu.Unlock()
	if sess == nil {
		return
	}
	sess.cancel()
	select {
	case <-sess.doneCh:
	case <-time.After(1500 * time.Millisecond):
	}
}

// IsRunning returns whether a capture session is currently active.
func (e *Encoder) IsRunning() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.active != nil
}
