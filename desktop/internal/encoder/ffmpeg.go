package encoder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

type ProfileParams struct {
	FPS        int
	Maxrate    string
	Bufsize    string
	GOP        int
	ScaleWidth int
}

var qualityProfiles = map[string]ProfileParams{
	"high": {
		FPS:     60,
		Maxrate: "10M",
		Bufsize: "2M",
		GOP:     60,
	},
	"medium": {
		FPS:     30,
		Maxrate: "4M",
		Bufsize: "1M",
		GOP:     60,
	},
	"low": {
		FPS:        24,
		Maxrate:    "2M",
		Bufsize:    "500K",
		GOP:        48,
		ScaleWidth: 1280,
	},
}

type tailBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (tb *tailBuffer) Write(p []byte) (int, error) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	const maxKeep = 4096
	if tb.buf.Len()+len(p) > maxKeep*2 {
		cur := tb.buf.Bytes()
		if len(cur) > maxKeep {
			cur = cur[len(cur)-maxKeep:]
		}
		tb.buf.Reset()
		tb.buf.Write(cur)
	}
	return tb.buf.Write(p)
}

func (tb *tailBuffer) String() string {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return tb.buf.String()
}

func getProfile(quality string) ProfileParams {
	if p, ok := qualityProfiles[quality]; ok {
		return p
	}
	return qualityProfiles["high"]
}

func effectiveFPS(codec string, p ProfileParams) int {
	if codec == "libx264" && p.FPS > 30 {
		// Software encoding at 60fps starves VM / Windows Sandbox vCPUs; cap at 30fps.
		return 30
	}
	return p.FPS
}

func appendCodecArgs(args []string, codec string, p ProfileParams) []string {
	// NOTE: Use "+low_delay" (additive) so we do NOT clear +global_header set by the FLV muxer!
	if codec == "libx264" {
		fps := effectiveFPS(codec, p)
		gop := p.GOP
		if fps < p.FPS && gop > fps*2 {
			gop = fps * 2
		}
		return append(args,
			"-c:v", "libx264",
			"-preset", "ultrafast",
			"-tune", "zerolatency",
			"-profile:v", "baseline",
			"-bf", "0",
			"-crf", "26",
			"-maxrate", p.Maxrate,
			"-bufsize", p.Bufsize,
			"-g", fmt.Sprintf("%d", gop),
			"-x264-params", "aud=1",
			"-avioflags", "direct",
			"-fflags", "nobuffer",
			"-flags", "+low_delay",
			"-flush_packets", "1",
			"-f", "flv", "pipe:1",
		)
	}

	return append(args,
		"-c:v", "h264_nvenc",
		"-preset", "p1",
		"-tune", "ull",
		"-zerolatency", "1",
		"-delay", "0",
		"-aud", "1",
		"-forced-idr", "1",
		"-profile:v", "baseline",
		"-bf", "0",
		"-b_ref_mode", "0",
		"-rc", "vbr",
		"-cq", "25",
		"-qmin", "18",
		"-qmax", "34",
		"-maxrate", p.Maxrate,
		"-bufsize", p.Bufsize,
		"-spatial-aq", "1",
		"-aq-strength", "6",
		"-g", fmt.Sprintf("%d", p.GOP),
		"-avioflags", "direct",
		"-fflags", "nobuffer",
		"-flags", "+low_delay",
		"-flush_packets", "1",
		"-f", "flv", "pipe:1",
	)
}

func buildDDAArgs(quality string, outputIdx, monitorWidth int, codec string) []string {
	p := getProfile(quality)
	fps := effectiveFPS(codec, p)
	filter := fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=0:output_fmt=bgra:allow_fallback=1", outputIdx, fps)

	needsScale := p.ScaleWidth > 0 && (monitorWidth <= 0 || monitorWidth > p.ScaleWidth)
	if needsScale {
		filter += fmt.Sprintf(",hwdownload,format=bgra,scale=%d:-2:flags=fast_bilinear", p.ScaleWidth)
		if codec == "libx264" {
			filter += ",format=yuv420p"
		}
	} else if codec == "libx264" {
		filter += ",hwdownload,format=bgra,format=yuv420p"
	}

	args := []string{"-hide_banner", "-loglevel", "error", "-filter_complex", filter}
	return appendCodecArgs(args, codec, p)
}

func buildGDIArgs(quality string, offsetX, offsetY, width, height int, codec string) []string {
	p := getProfile(quality)
	fps := effectiveFPS(codec, p)
	if width <= 0 {
		width = 1920
	}
	if height <= 0 {
		height = 1080
	}
	width = width &^ 1
	height = height &^ 1

	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-f", "gdigrab",
		"-draw_mouse", "0",
		"-framerate", fmt.Sprintf("%d", fps),
		"-offset_x", fmt.Sprintf("%d", offsetX),
		"-offset_y", fmt.Sprintf("%d", offsetY),
		"-video_size", fmt.Sprintf("%dx%d", width, height),
		"-i", "desktop",
	}

	if p.ScaleWidth > 0 && width > p.ScaleWidth {
		args = append(args, "-vf", fmt.Sprintf("scale=%d:-2:flags=fast_bilinear,format=yuv420p", p.ScaleWidth))
	} else {
		args = append(args, "-vf", "format=yuv420p")
	}

	return appendCodecArgs(args, codec, p)
}

type Encoder struct {
	mu            sync.Mutex
	cmd           *exec.Cmd
	Stdout        io.ReadCloser
	reader        *FrameReader
	firstFrame    *Frame
	running       bool
	gen           uint64
	activeCapture string
	nvencBroken   bool
	ddaBroken     bool
}

func New() *Encoder {
	return &Encoder{}
}

func isNVENCUnsupported(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "nvenc") ||
		strings.Contains(s, "nvcuda") ||
		strings.Contains(s, "no capable devices") ||
		strings.Contains(s, "cannot load")
}

func (e *Encoder) spawnAndProbe(ctx context.Context, name string, args []string, probeTimeout time.Duration) (*exec.Cmd, io.ReadCloser, *FrameReader, *Frame, string, error) {
	if ctx.Err() != nil {
		return nil, nil, nil, nil, "", ctx.Err()
	}

	cmd := exec.Command("ffmpeg", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, nil, "", err
	}
	stderr := &tailBuffer{}
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		return nil, nil, nil, nil, "", err
	}

	reader := NewFrameReader(stdout)
	type probeResult struct {
		frame *Frame
		err   error
	}
	ch := make(chan probeResult, 1)
	go func() {
		f, fErr := reader.NextFrame()
		ch <- probeResult{frame: f, err: fErr}
	}()

	cleanup := func() {
		_ = stdout.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}

	timer := time.NewTimer(probeTimeout)
	defer timer.Stop()

	select {
	case res := <-ch:
		if res.err == nil && res.frame != nil {
			return cmd, stdout, reader, res.frame, "", nil
		}
		cleanup()
		errText := stderr.String()
		log.Printf("[encoder] %s probe failed: %v (stderr: %s)", name, res.err, errText)
		return nil, nil, nil, nil, errText, fmt.Errorf("%s failed: %w", name, res.err)
	case <-ctx.Done():
		cleanup()
		<-ch
		return nil, nil, nil, nil, "", ctx.Err()
	case <-timer.C:
		cleanup()
		<-ch
		errText := stderr.String()
		log.Printf("[encoder] %s probe timeout after %v (stderr: %s)", name, probeTimeout, errText)
		return nil, nil, nil, nil, errText, fmt.Errorf("%s probe timeout", name)
	}
}

func (e *Encoder) StartWithContext(ctx context.Context, quality string, outputIdx, offsetX, offsetY, width, height int) error {
	e.mu.Lock()
	skipNVENC := e.nvencBroken
	skipDDA := e.ddaBroken
	e.mu.Unlock()

	type candidate struct {
		name    string
		capture string
		codec   string
		timeout time.Duration
		args    []string
	}

	var candidates []candidate
	if !skipNVENC {
		if !skipDDA {
			candidates = append(candidates, candidate{
				name: "ddagrab+nvenc", capture: "ddagrab", codec: "h264_nvenc",
				timeout: 1800 * time.Millisecond,
				args:    buildDDAArgs(quality, outputIdx, width, "h264_nvenc"),
			})
		}
		candidates = append(candidates, candidate{
			name: "gdigrab+nvenc", capture: "gdigrab", codec: "h264_nvenc",
			timeout: 2200 * time.Millisecond,
			args:    buildGDIArgs(quality, offsetX, offsetY, width, height, "h264_nvenc"),
		})
	}
	if !skipDDA {
		candidates = append(candidates, candidate{
			name: "ddagrab+libx264", capture: "ddagrab", codec: "libx264",
			timeout: 3500 * time.Millisecond,
			args:    buildDDAArgs(quality, outputIdx, width, "libx264"),
		})
	}
	candidates = append(candidates, candidate{
		name: "gdigrab+libx264", capture: "gdigrab", codec: "libx264",
		timeout: 4500 * time.Millisecond,
		args:    buildGDIArgs(quality, offsetX, offsetY, width, height, "libx264"),
	})

	var lastErr error
	for _, cand := range candidates {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if cand.codec == "h264_nvenc" {
			e.mu.Lock()
			alreadyBroken := e.nvencBroken
			e.mu.Unlock()
			if alreadyBroken {
				continue
			}
		}

		cmd, stdout, reader, firstFrame, errText, err := e.spawnAndProbe(ctx, cand.name, cand.args, cand.timeout)
		if err == nil {
			e.mu.Lock()
			if ctx.Err() != nil {
				e.mu.Unlock()
				_ = stdout.Close()
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
				}
				_ = cmd.Wait()
				return ctx.Err()
			}
			if e.running {
				e.stopLocked()
			}
			log.Printf("[encoder] started pipeline: %s (%dx%d quality=%s)", cand.name, width, height, quality)
			e.cmd = cmd
			e.Stdout = stdout
			e.reader = reader
			e.firstFrame = firstFrame
			e.running = true
			e.activeCapture = cand.capture
			e.gen++
			e.mu.Unlock()
			return nil
		}

		if cand.codec == "h264_nvenc" && isNVENCUnsupported(errText) {
			e.mu.Lock()
			e.nvencBroken = true
			e.mu.Unlock()
		}
		lastErr = err
	}

	if lastErr == nil {
		lastErr = errors.New("no video encoder pipeline succeeded")
	}
	return lastErr
}

func (e *Encoder) StartWithMonitor(quality string, outputIdx, offsetX, offsetY, width, height int) error {
	return e.StartWithContext(context.Background(), quality, outputIdx, offsetX, offsetY, width, height)
}

func (e *Encoder) Start(quality string) error {
	return e.StartWithMonitor(quality, 0, 0, 0, 1920, 1080)
}

func (e *Encoder) CurrentGen() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.gen
}

// MarkActiveCaptureStalled disables ddagrab for future starts if the stalled
// pipeline was using ddagrab (common in Windows Sandbox / virtual indirect displays).
func (e *Encoder) MarkActiveCaptureStalled(gen uint64) {
	e.mu.Lock()
	if e.gen == gen && e.activeCapture == "ddagrab" {
		log.Printf("[encoder] ddagrab stalled after startup; switching future captures to gdigrab")
		e.ddaBroken = true
	}
	e.mu.Unlock()
}

func (e *Encoder) NextFrame() (*Frame, error) {
	e.mu.Lock()
	if !e.running || e.reader == nil {
		e.mu.Unlock()
		return nil, io.EOF
	}
	if e.firstFrame != nil {
		f := e.firstFrame
		e.firstFrame = nil
		e.mu.Unlock()
		return f, nil
	}
	reader := e.reader
	e.mu.Unlock()

	return reader.NextFrame()
}

func (e *Encoder) StopIfGen(gen uint64) {
	e.mu.Lock()
	if !e.running || e.gen != gen {
		e.mu.Unlock()
		return
	}
	e.stopLocked()
	e.mu.Unlock()
}

func (e *Encoder) Stop() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.running {
		return
	}
	e.stopLocked()
}

func (e *Encoder) stopLocked() {
	if e.cmd != nil && e.cmd.Process != nil {
		_ = e.cmd.Process.Kill()
	}
	if e.Stdout != nil {
		_ = e.Stdout.Close()
	}
	if e.cmd != nil {
		_ = e.cmd.Wait()
	}

	e.running = false
	e.cmd = nil
	e.Stdout = nil
	e.reader = nil
	e.firstFrame = nil
	e.activeCapture = ""
}

func (e *Encoder) IsRunning() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running
}
