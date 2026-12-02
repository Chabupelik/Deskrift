package encoder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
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

func appendCodecArgs(args []string, codec string, p ProfileParams) []string {
	// NOTE: Use "+low_delay" (additive) so we do NOT clear +global_header set by the FLV muxer!
	if codec == "libx264" {
		return append(args,
			"-c:v", "libx264",
			"-preset", "ultrafast",
			"-tune", "zerolatency",
			"-profile:v", "baseline",
			"-bf", "0",
			"-crf", "24",
			"-maxrate", p.Maxrate,
			"-bufsize", p.Bufsize,
			"-g", fmt.Sprintf("%d", p.GOP),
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
	filter := fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=0:output_fmt=bgra:allow_fallback=1", outputIdx, p.FPS)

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
		"-framerate", fmt.Sprintf("%d", p.FPS),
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
	mu         sync.Mutex
	cmd        *exec.Cmd
	Stdout     io.ReadCloser
	reader     *FrameReader
	firstFrame *Frame
	running    bool
	gen        uint64
}

func New() *Encoder {
	return &Encoder{}
}

func (e *Encoder) spawnAndProbe(ctx context.Context, name string, args []string) (*exec.Cmd, io.ReadCloser, *FrameReader, *Frame, error) {
	if ctx.Err() != nil {
		return nil, nil, nil, nil, ctx.Err()
	}

	cmd := exec.Command("ffmpeg", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	stderr := &tailBuffer{}
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		return nil, nil, nil, nil, err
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

	timer := time.NewTimer(1500 * time.Millisecond)
	defer timer.Stop()

	select {
	case res := <-ch:
		if res.err == nil && res.frame != nil {
			return cmd, stdout, reader, res.frame, nil
		}
		cleanup()
		log.Printf("[encoder] %s probe failed: %v (stderr: %s)", name, res.err, stderr.String())
		return nil, nil, nil, nil, fmt.Errorf("%s failed: %w", name, res.err)
	case <-ctx.Done():
		cleanup()
		<-ch
		return nil, nil, nil, nil, ctx.Err()
	case <-timer.C:
		cleanup()
		<-ch
		log.Printf("[encoder] %s probe timeout (stderr: %s)", name, stderr.String())
		return nil, nil, nil, nil, fmt.Errorf("%s probe timeout", name)
	}
}

func (e *Encoder) StartWithContext(ctx context.Context, quality string, outputIdx, offsetX, offsetY, width, height int) error {
	candidates := []struct {
		name string
		args []string
	}{
		{"ddagrab+nvenc", buildDDAArgs(quality, outputIdx, width, "h264_nvenc")},
		{"gdigrab+nvenc", buildGDIArgs(quality, offsetX, offsetY, width, height, "h264_nvenc")},
		{"ddagrab+libx264", buildDDAArgs(quality, outputIdx, width, "libx264")},
		{"gdigrab+libx264", buildGDIArgs(quality, offsetX, offsetY, width, height, "libx264")},
	}

	var lastErr error
	for _, cand := range candidates {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		cmd, stdout, reader, firstFrame, err := e.spawnAndProbe(ctx, cand.name, cand.args)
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
			e.gen++
			e.mu.Unlock()
			return nil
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
}

func (e *Encoder) IsRunning() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running
}
