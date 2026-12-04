package relay

import (
	"context"
	"encoding/json"
	"log"
	"math"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"deskrift/internal/config"
	"deskrift/internal/cursor"
	"deskrift/internal/encoder"
	"deskrift/internal/input"
	"deskrift/internal/monitor"
)

const (
	reconnectDelay       = 3 * time.Second
	pingInterval         = 10 * time.Second
	pongTimeout          = 30 * time.Second
	writeTimeout         = 10 * time.Second
	videoQueueCapacity   = 6
	keyframeCooldown     = 250 * time.Millisecond
	cursorPollInterval   = 16 * time.Millisecond
	frameReadTimeout     = 4000 * time.Millisecond
	probeInterval        = 200 * time.Millisecond
	maxQueueDelay        = 320 * time.Millisecond
	minCongestionTimeout = 420 * time.Millisecond
	maxPauseDuration     = 1600 * time.Millisecond
)

const (
	StatusNotConfigured = "Требуется настройка"
	StatusDisconnected  = "Отключено"
	StatusConnecting    = "Подключение..."
	StatusStandby       = "В сети (ожидание)"
	StatusStreaming     = "Трансляция активна"
)

type probeEntry struct {
	id     uint32
	sentAt time.Time
}

// pipeMonitor tracks end-to-end WebSocket/tunnel delivery latency using periodic v_probe/v_ack pairs.
// If downstream buffers (TCP/Nginx/tunnel/decoder) accumulate >~350ms of video frames, it pauses
// frame pushes until the backlog drains and triggers a fresh IDR keyframe so latency snaps back to live.
type pipeMonitor struct {
	mu           sync.Mutex
	onResume     func()
	enabled      bool
	paused       bool
	pauseGen     uint64
	pauseUntil   time.Time
	hardDeadline time.Time
	minRTT       time.Duration
	minRTSSetAt  time.Time
	decodeQ      int
	probes       []probeEntry
	lastProbeAt  time.Time
}

func newPipeMonitor(onResume func()) *pipeMonitor {
	return &pipeMonitor{onResume: onResume}
}

func (pm *pipeMonitor) reset() {
	pm.mu.Lock()
	pm.paused = false
	pm.pauseGen++
	pm.probes = pm.probes[:0]
	pm.decodeQ = 0
	pm.mu.Unlock()
}

func (pm *pipeMonitor) onProbeSent(id uint32, now time.Time) {
	pm.mu.Lock()
	if len(pm.probes) >= 32 {
		copy(pm.probes, pm.probes[1:])
		pm.probes[len(pm.probes)-1] = probeEntry{id: id, sentAt: now}
	} else {
		pm.probes = append(pm.probes, probeEntry{id: id, sentAt: now})
	}
	pm.lastProbeAt = now
	pm.mu.Unlock()
}

func (pm *pipeMonitor) enterPauseLocked(now time.Time, hold time.Duration) {
	if pm.paused {
		return
	}
	pm.paused = true
	pm.pauseGen++
	gen := pm.pauseGen
	pm.pauseUntil = now.Add(hold)
	pm.hardDeadline = now.Add(maxPauseDuration)
	cb := pm.onResume
	wait := maxPauseDuration
	if len(pm.probes) == 0 && hold < wait {
		wait = hold
	}
	time.AfterFunc(wait, func() {
		if pm.finishPauseByGen(gen) && cb != nil {
			cb()
		}
	})
}

func (pm *pipeMonitor) finishPauseByGen(gen uint64) bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if !pm.paused || pm.pauseGen != gen {
		return false
	}
	pm.paused = false
	pm.probes = pm.probes[:0]
	pm.decodeQ = 0
	return true
}

func (pm *pipeMonitor) onAck(id uint32, decodeQ int, now time.Time) {
	var resumeNow bool
	var scheduleDelay time.Duration
	var scheduleGen uint64

	pm.mu.Lock()
	pm.enabled = true
	pm.decodeQ = decodeQ

	var rtt time.Duration
	found := false
	cut := 0
	for i, p := range pm.probes {
		if p.id <= id {
			cut = i + 1
			if p.id == id {
				rtt = now.Sub(p.sentAt)
				found = true
			}
		} else {
			break
		}
	}
	if cut > 0 {
		copy(pm.probes, pm.probes[cut:])
		pm.probes = pm.probes[:len(pm.probes)-cut]
	}

	if found {
		if rtt < 15*time.Millisecond {
			rtt = 15 * time.Millisecond
		}
		if pm.minRTT == 0 || rtt < pm.minRTT || now.Sub(pm.minRTSSetAt) > 20*time.Second {
			pm.minRTT = rtt
			pm.minRTSSetAt = now
		}
	}

	if !pm.paused {
		congestedByRTT := found && pm.minRTT > 0 && (rtt-pm.minRTT) > maxQueueDelay
		if congestedByRTT || decodeQ >= 5 {
			pm.enterPauseLocked(now, 150*time.Millisecond)
		}
	} else if len(pm.probes) == 0 && decodeQ <= 2 {
		if !now.Before(pm.pauseUntil) {
			pm.paused = false
			resumeNow = true
		} else {
			scheduleDelay = pm.pauseUntil.Sub(now)
			scheduleGen = pm.pauseGen
		}
	}
	cb := pm.onResume
	pm.mu.Unlock()

	if resumeNow && cb != nil {
		cb()
	} else if scheduleDelay > 0 && cb != nil {
		time.AfterFunc(scheduleDelay, func() {
			if pm.finishPauseByGen(scheduleGen) {
				cb()
			}
		})
	}
}

func (pm *pipeMonitor) shouldDropFrame(now time.Time) bool {
	var resumeNow bool
	pm.mu.Lock()
	if !pm.enabled {
		pm.mu.Unlock()
		return false
	}

	if !pm.paused {
		threshold := pm.minRTT + maxQueueDelay
		if threshold < minCongestionTimeout {
			threshold = minCongestionTimeout
		}
		if len(pm.probes) > 0 && now.Sub(pm.probes[0].sentAt) > threshold {
			pm.enterPauseLocked(now, 150*time.Millisecond)
		} else if pm.decodeQ >= 5 {
			pm.enterPauseLocked(now, 150*time.Millisecond)
		}
	} else if (len(pm.probes) == 0 && pm.decodeQ <= 2 && !now.Before(pm.pauseUntil)) || !now.Before(pm.hardDeadline) {
		pm.paused = false
		pm.probes = pm.probes[:0]
		pm.decodeQ = 0
		resumeNow = true
	}
	paused := pm.paused
	cb := pm.onResume
	pm.mu.Unlock()

	if resumeNow && cb != nil {
		cb()
	}
	return paused
}

type writeMsg struct {
	msgType int
	data    []byte
}

type connSession struct {
	conn        *websocket.Conn
	ctx         context.Context
	cancel      context.CancelFunc
	ctrlCh      chan writeMsg
	vidCh       chan []byte
	pipe        *pipeMonitor
	nextProbeID atomic.Uint32
}

func (s *connSession) sendCtrl(msgType int, data []byte) {
	if s == nil {
		return
	}
	select {
	case s.ctrlCh <- writeMsg{msgType: msgType, data: data}:
	case <-s.ctx.Done():
	default:
	}
}

type Client struct {
	mu                sync.Mutex
	cfg               *config.Config
	enc               *encoder.Encoder
	input             *input.Handler
	monitors          []monitor.Monitor
	currentMonitorIdx int
	session           *connSession
	streamCancel      context.CancelFunc
	streamGen         uint64
	activeQuality     string
	activeFPS         int
	lastKeyframeReq   time.Time
	done              chan struct{}
	status            string
	onStatusChange    func(string)
}

var wsDialer = websocket.Dialer{
	ReadBufferSize:    64 * 1024,
	WriteBufferSize:   256 * 1024,
	HandshakeTimeout:  10 * time.Second,
	EnableCompression: false,
}

func New(cfg *config.Config, enc *encoder.Encoder, inp *input.Handler) *Client {
	initialStatus := StatusDisconnected
	if cfg.ServerURL == "" || cfg.PCSecret == "" {
		initialStatus = StatusNotConfigured
	}

	mons := monitor.GetAllMonitors()
	if len(mons) > 0 {
		inp.SetMonitor(mons[0])
	}

	return &Client{
		cfg:               cfg,
		enc:               enc,
		input:             inp,
		monitors:          mons,
		currentMonitorIdx: 0,
		done:              make(chan struct{}),
		status:            initialStatus,
	}
}

func (c *Client) SetStatusCallback(cb func(string)) {
	c.mu.Lock()
	c.onStatusChange = cb
	current := c.status
	c.mu.Unlock()

	if cb != nil {
		cb(current)
	}
}

func (c *Client) setStatus(s string) {
	c.mu.Lock()
	c.status = s
	cb := c.onStatusChange
	c.mu.Unlock()

	if cb != nil {
		cb(s)
	}
}

func (c *Client) GetStatus() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

func (c *Client) UpdateConfig(newCfg *config.Config) {
	c.mu.Lock()
	c.cfg = newCfg
	sess := c.session
	c.mu.Unlock()

	if sess != nil {
		sess.cancel()
		_ = sess.conn.Close()
	}
}

func (c *Client) Run() error {
	for {
		select {
		case <-c.done:
			return nil
		default:
		}

		c.mu.Lock()
		serverURL := strings.TrimSpace(c.cfg.ServerURL)
		pcSecret := strings.TrimSpace(c.cfg.PCSecret)
		c.mu.Unlock()

		if serverURL == "" || pcSecret == "" {
			c.setStatus(StatusNotConfigured)
			select {
			case <-c.done:
				return nil
			case <-time.After(2 * time.Second):
				continue
			}
		}

		c.setStatus(StatusConnecting)
		if err := c.connect(serverURL, pcSecret); err != nil {
			log.Printf("[relay] connection closed: %v", err)
			c.setStatus(StatusDisconnected)
			select {
			case <-c.done:
				return nil
			case <-time.After(reconnectDelay):
				continue
			}
		}
	}
}

func (c *Client) connect(serverURL, pcSecret string) error {
	targetURL := strings.TrimRight(serverURL, "/") + "/ws/pc?token=" + url.QueryEscape(pcSecret)
	u, err := url.Parse(targetURL)
	if err != nil {
		return err
	}

	conn, _, err := wsDialer.Dial(u.String(), nil)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	sess := &connSession{
		conn:   conn,
		ctx:    ctx,
		cancel: cancel,
		ctrlCh: make(chan writeMsg, 64),
		vidCh:  make(chan []byte, videoQueueCapacity),
		pipe:   newPipeMonitor(c.enc.RequestIDR),
	}

	_ = conn.SetReadDeadline(time.Now().Add(pongTimeout))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(pongTimeout))
	})
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(pongTimeout))
		return conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(writeTimeout))
	})

	c.mu.Lock()
	c.session = sess
	c.mu.Unlock()

	// Single writer goroutine for the entire WebSocket lifetime:
	// strictly prioritizes control/cursor messages over binary video frames.
	go c.runWriter(sess)
	go c.runPinger(sess)

	defer func() {
		cancel()
		c.mu.Lock()
		if c.session == sess {
			c.session = nil
		}
		c.mu.Unlock()
		_ = conn.Close()
		c.stopStreaming()
	}()

	c.setStatus(StatusStandby)

	for {
		msgType, msg, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		_ = conn.SetReadDeadline(time.Now().Add(pongTimeout))

		if msgType != websocket.TextMessage {
			continue
		}

		var ev input.InputEvent
		if err := json.Unmarshal(msg, &ev); err != nil {
			continue
		}

		switch ev.Type {
		case "start_stream":
			log.Printf("[relay] cmd: start_stream")
			c.startStreaming(sess)
		case "stop_stream":
			log.Printf("[relay] cmd: stop_stream")
			c.stopStreaming()
		case "switch_monitor":
			log.Printf("[relay] cmd: switch_monitor")
			c.switchMonitor(-1)
		case "set_monitor":
			log.Printf("[relay] cmd: set_monitor index=%d", ev.Index)
			c.switchMonitor(ev.Index)
		case "set_quality":
			log.Printf("[relay] cmd: set_quality quality=%q fps=%d", ev.Quality, ev.FPS)
			c.setStreamProfile(ev.Quality, ev.FPS)
		case "request_keyframe":
			log.Printf("[relay] cmd: request_keyframe")
			c.handleKeyframeRequest()
		case "v_ack":
			sess.pipe.onAck(ev.ID, ev.Q, time.Now())
		default:
			c.input.HandleEvent(&ev)
		}
	}
}

func (c *Client) runWriter(sess *connSession) {
	for {
		// Always drain control/cursor/ping messages first so input feedback never waits behind video.
		select {
		case <-sess.ctx.Done():
			return
		case m := <-sess.ctrlCh:
			_ = sess.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := sess.conn.WriteMessage(m.msgType, m.data); err != nil {
				sess.cancel()
				_ = sess.conn.Close()
				return
			}
			continue
		default:
		}

		select {
		case <-sess.ctx.Done():
			return
		case m := <-sess.ctrlCh:
			_ = sess.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := sess.conn.WriteMessage(m.msgType, m.data); err != nil {
				sess.cancel()
				_ = sess.conn.Close()
				return
			}
		case frame := <-sess.vidCh:
			_ = sess.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := sess.conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
				sess.cancel()
				_ = sess.conn.Close()
				return
			}
			now := time.Now()
			sess.pipe.mu.Lock()
			due := now.Sub(sess.pipe.lastProbeAt) >= probeInterval
			sess.pipe.mu.Unlock()
			if due {
				pid := sess.nextProbeID.Add(1)
				probeMsg, _ := json.Marshal(map[string]any{"type": "v_probe", "id": pid})
				_ = sess.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
				if err := sess.conn.WriteMessage(websocket.TextMessage, probeMsg); err != nil {
					sess.cancel()
					_ = sess.conn.Close()
					return
				}
				sess.pipe.onProbeSent(pid, time.Now())
			}
		}
	}
}

func (c *Client) runPinger(sess *connSession) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-sess.ctx.Done():
			return
		case <-ticker.C:
			sess.sendCtrl(websocket.PingMessage, nil)
		}
	}
}

func (c *Client) sendMonitorInfo(sess *connSession, mon monitor.Monitor, count, current int) {
	msg, err := json.Marshal(map[string]any{
		"type":    "monitor_info",
		"count":   count,
		"current": current + 1,
		"width":   mon.Width,
		"height":  mon.Height,
	})
	if err == nil {
		sess.sendCtrl(websocket.TextMessage, msg)
	}
}

func (c *Client) sendVideoConfig(sess *connSession, codec string, width, height int) {
	if codec == "" {
		return
	}
	msg, err := json.Marshal(map[string]any{
		"type":   "video_config",
		"codec":  codec,
		"width":  width,
		"height": height,
	})
	if err == nil {
		sess.sendCtrl(websocket.TextMessage, msg)
	}
}

func (c *Client) switchMonitor(targetIdx int) {
	mons := monitor.GetAllMonitors()

	c.mu.Lock()
	c.monitors = mons
	if len(c.monitors) == 0 {
		c.mu.Unlock()
		return
	}
	if targetIdx >= 0 {
		c.currentMonitorIdx = targetIdx % len(c.monitors)
	} else {
		c.currentMonitorIdx = (c.currentMonitorIdx + 1) % len(c.monitors)
	}
	activeMon := c.monitors[c.currentMonitorIdx]
	count := len(c.monitors)
	current := c.currentMonitorIdx
	sess := c.session
	isStreaming := c.streamCancel != nil
	c.mu.Unlock()

	c.input.SetMonitor(activeMon)
	if sess != nil {
		c.sendMonitorInfo(sess, activeMon, count, current)
	}

	if isStreaming && sess != nil {
		c.stopStreaming()
		c.startStreaming(sess)
	}
}

func (c *Client) handleKeyframeRequest() {
	c.mu.Lock()
	isStreaming := c.streamCancel != nil
	now := time.Now()
	if !isStreaming || now.Sub(c.lastKeyframeReq) < keyframeCooldown {
		c.mu.Unlock()
		return
	}
	c.lastKeyframeReq = now
	c.mu.Unlock()

	c.enc.RequestIDR()
}

func (c *Client) setStreamProfile(quality string, fps int) {
	c.mu.Lock()
	curQ := c.cfg.Quality
	if curQ == "" {
		curQ = "high"
	}
	nextQ := strings.ToLower(strings.TrimSpace(quality))
	switch nextQ {
	case "high", "medium", "low":
	default:
		nextQ = curQ
	}
	nextEff := encoder.ResolveProfileParams(nextQ, fps)
	curEff := encoder.ResolveProfileParams(c.activeQuality, c.activeFPS)
	isStreaming := c.streamCancel != nil
	sess := c.session

	unchanged := isStreaming && c.activeQuality == nextQ && curEff.FPS == nextEff.FPS
	c.cfg.Quality = nextQ
	c.cfg.FPS = nextEff.FPS
	cfgCopy := *c.cfg
	c.mu.Unlock()

	_ = cfgCopy.Save()
	if unchanged || !isStreaming || sess == nil {
		return
	}

	c.stopStreaming()
	c.startStreaming(sess)
}

func (c *Client) startStreaming(sess *connSession) {
	if sess == nil {
		return
	}
	mons := monitor.GetAllMonitors()

	c.mu.Lock()
	if c.streamCancel != nil {
		c.mu.Unlock()
		return
	}
	quality := c.cfg.Quality
	if quality == "" {
		quality = "high"
	}
	fps := c.cfg.FPS
	c.monitors = mons
	if c.currentMonitorIdx >= len(c.monitors) {
		c.currentMonitorIdx = 0
	}
	activeMon := c.monitors[c.currentMonitorIdx]
	count := len(c.monitors)
	current := c.currentMonitorIdx

	streamCtx, streamCancel := context.WithCancel(sess.ctx)
	c.streamCancel = streamCancel
	c.streamGen++
	c.activeQuality = quality
	c.activeFPS = encoder.ResolveProfileParams(quality, fps).FPS
	c.mu.Unlock()

	c.input.SetMonitor(activeMon)
	c.sendMonitorInfo(sess, activeMon, count, current)
	c.setStatus(StatusStreaming)

	// Drain any stale frames left in vidCh from a prior stream session
	sess.pipe.reset()
	for {
		select {
		case <-sess.vidCh:
		default:
			goto drained
		}
	}
drained:

	// Video capture/encoder supervisor goroutine
	go func() {
		for {
			if streamCtx.Err() != nil {
				return
			}

			c.mu.Lock()
			q := c.cfg.Quality
			reqFPS := c.cfg.FPS
			if q == "" {
				q = quality
			}
			effFPS := encoder.ResolveProfileParams(q, reqFPS).FPS
			c.activeQuality = q
			c.activeFPS = effFPS
			monsNow := monitor.GetAllMonitors()
			c.monitors = monsNow
			if c.currentMonitorIdx >= len(c.monitors) {
				c.currentMonitorIdx = 0
			}
			mon := c.monitors[c.currentMonitorIdx]
			cnt := len(c.monitors)
			cur := c.currentMonitorIdx
			c.mu.Unlock()

			c.input.SetMonitor(mon)
			c.sendMonitorInfo(sess, mon, cnt, cur)

			if err := c.enc.StartWithParams(streamCtx, q, reqFPS, mon.Index, mon.Left, mon.Top, mon.Width, mon.Height); err != nil {
				log.Printf("[relay] encoder start error: %v", err)
				select {
				case <-streamCtx.Done():
					return
				case <-time.After(300 * time.Millisecond):
					continue
				}
			}
			encGen := c.enc.CurrentGen()
			sentConfig := false
			droppingUntilKey := false
			frameCount := 0

			for streamCtx.Err() == nil {
				var stalled atomic.Bool
				var watchdog *time.Timer
				if frameCount == 0 {
					watchdog = time.AfterFunc(frameReadTimeout, func() {
						stalled.Store(true)
						log.Printf("[relay] initial frame timeout (%v); restarting pipeline", frameReadTimeout)
						c.enc.MarkActiveCaptureStalled(encGen)
						c.enc.StopIfGen(encGen)
					})
				}
				frame, err := c.enc.NextFrame()
				if watchdog != nil {
					watchdog.Stop()
				}
				if err != nil {
					if !stalled.Load() && frameCount <= 2 && streamCtx.Err() == nil {
						log.Printf("[relay] encoder exited early after %d frames: %v", frameCount, err)
						c.enc.MarkActiveCaptureStalled(encGen)
					} else {
						log.Printf("[relay] encoder stream ended after %d frames: %v", frameCount, err)
					}
					break
				}
				frameCount++

				if !sentConfig && frame.Codec != "" {
					streamW, streamH := mon.Width, mon.Height
					if frame.Width > 0 && frame.Height > 0 {
						streamW, streamH = frame.Width, frame.Height
					}
					log.Printf("[relay] sending video_config codec=%s (%dx%d), firstFrame isKey=%v bytes=%d", frame.Codec, streamW, streamH, frame.IsKey, len(frame.Data))
					c.sendVideoConfig(sess, frame.Codec, streamW, streamH)
					sentConfig = true
				}

				if sentConfig && sess.pipe.shouldDropFrame(time.Now()) {
					droppingUntilKey = true
					continue
				}

				if !frame.IsKey && droppingUntilKey {
					continue
				}

				payload := make([]byte, 1+len(frame.Data))
				if frame.IsKey {
					payload[0] = 1
					// Drain queued stale frames on IDR so latency immediately snaps back to 0.
					for {
						select {
						case <-sess.vidCh:
						default:
							goto ready
						}
					}
				ready:
					droppingUntilKey = false
				}
				copy(payload[1:], frame.Data)

				select {
				case sess.vidCh <- payload:
				case <-streamCtx.Done():
					c.enc.StopIfGen(encGen)
					return
				default:
					if frame.IsKey {
						// Queue full even after drain race — drop one and push keyframe
						select {
						case <-sess.vidCh:
						default:
						}
						select {
						case sess.vidCh <- payload:
						default:
						}
					} else {
						// Never drop individual P-frames and keep sending later P-frames;
						// pause until an immediate forced IDR keyframe arrives.
						if !droppingUntilKey {
							droppingUntilKey = true
							c.enc.RequestIDR()
						}
					}
				}
			}

			c.enc.StopIfGen(encGen)
			if streamCtx.Err() != nil {
				return
			}
			select {
			case <-streamCtx.Done():
				return
			case <-time.After(80 * time.Millisecond):
			}
		}
	}()

	// Cursor state & position polling goroutine (~60 Hz, sends over priority ctrlCh)
	go func() {
		ticker := time.NewTicker(cursorPollInterval)
		defer ticker.Stop()
		lastCSS := ""
		var lastX int32 = -999999
		var lastY int32 = -999999
		lastVisible := false
		initialized := false

		for {
			select {
			case <-streamCtx.Done():
				return
			case <-ticker.C:
				c.mu.Lock()
				var mon monitor.Monitor
				if c.currentMonitorIdx < len(c.monitors) {
					mon = c.monitors[c.currentMonitorIdx]
				}
				c.mu.Unlock()

				st := cursor.GetState()
				inMon := st.Visible && mon.Width > 0 && mon.Height > 0 &&
					int(st.X) >= mon.Left && int(st.X) < mon.Left+mon.Width &&
					int(st.Y) >= mon.Top && int(st.Y) < mon.Top+mon.Height

				if initialized && st.CSS == lastCSS && st.X == lastX && st.Y == lastY && inMon == lastVisible {
					continue
				}
				initialized = true
				lastCSS = st.CSS
				lastX = st.X
				lastY = st.Y
				lastVisible = inMon

				var normX, normY float64
				if inMon {
					normX = math.Round(float64(int(st.X)-mon.Left)/float64(mon.Width)*10000) / 10000
					normY = math.Round(float64(int(st.Y)-mon.Top)/float64(mon.Height)*10000) / 10000
				}

				msg, _ := json.Marshal(map[string]any{
					"type":    "cursor",
					"css":     st.CSS,
					"x":       normX,
					"y":       normY,
					"visible": inMon,
				})
				sess.sendCtrl(websocket.TextMessage, msg)
			}
		}
	}()
}

func (c *Client) stopStreaming() {
	c.mu.Lock()
	cancel := c.streamCancel
	c.streamCancel = nil
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	c.enc.Stop()
	if c.GetStatus() == StatusStreaming {
		c.setStatus(StatusStandby)
	}
}

func (c *Client) Stop() {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
	c.stopStreaming()

	c.mu.Lock()
	sess := c.session
	c.session = nil
	c.mu.Unlock()

	if sess != nil {
		sess.cancel()
		_ = sess.conn.Close()
	}
}
