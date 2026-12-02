package relay

import (
	"context"
	"encoding/json"
	"log"
	"net/url"
	"strings"
	"sync"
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
	keyframeCooldown     = 500 * time.Millisecond
	cursorPollInterval   = 16 * time.Millisecond
)

const (
	StatusNotConfigured = "Требуется настройка"
	StatusDisconnected  = "Отключено"
	StatusConnecting    = "Подключение..."
	StatusStandby       = "В сети (ожидание)"
	StatusStreaming     = "Трансляция активна"
)

type writeMsg struct {
	msgType int
	data    []byte
}

type connSession struct {
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	ctrlCh chan writeMsg
	vidCh  chan []byte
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
			c.startStreaming(sess)
		case "stop_stream":
			c.stopStreaming()
		case "switch_monitor":
			c.switchMonitor(-1)
		case "set_monitor":
			c.switchMonitor(ev.Index)
		case "request_keyframe":
			c.handleKeyframeRequest()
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
	sess := c.session
	isStreaming := c.streamCancel != nil
	now := time.Now()
	if !isStreaming || sess == nil || now.Sub(c.lastKeyframeReq) < keyframeCooldown {
		c.mu.Unlock()
		return
	}
	c.lastKeyframeReq = now
	c.mu.Unlock()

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
	c.mu.Unlock()

	c.input.SetMonitor(activeMon)
	c.sendMonitorInfo(sess, activeMon, count, current)
	c.setStatus(StatusStreaming)

	// Drain any stale frames left in vidCh from a prior stream session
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
			monsNow := monitor.GetAllMonitors()
			c.monitors = monsNow
			if c.currentMonitorIdx >= len(c.monitors) {
				c.currentMonitorIdx = 0
			}
			mon := c.monitors[c.currentMonitorIdx]
			cnt := len(c.monitors)
			cur := c.currentMonitorIdx
			c.mu.Unlock()

			if q == "" {
				q = quality
			}
			c.input.SetMonitor(mon)
			c.sendMonitorInfo(sess, mon, cnt, cur)

			if err := c.enc.StartWithContext(streamCtx, q, mon.Index, mon.Left, mon.Top, mon.Width, mon.Height); err != nil {
				log.Printf("[relay] encoder start error: %v", err)
				select {
				case <-streamCtx.Done():
					return
				case <-time.After(500 * time.Millisecond):
					continue
				}
			}
			encGen := c.enc.CurrentGen()
			sentConfig := false
			droppingUntilKey := false

			for streamCtx.Err() == nil {
				frame, err := c.enc.NextFrame()
				if err != nil {
					log.Printf("[relay] encoder stream ended: %v", err)
					break
				}

				if !sentConfig && frame.Codec != "" {
					c.sendVideoConfig(sess, frame.Codec, mon.Width, mon.Height)
					sentConfig = true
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
						// pause until the next IDR keyframe so H.264 reference chain stays intact.
						droppingUntilKey = true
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
			case <-time.After(300 * time.Millisecond):
			}
		}
	}()

	// Cursor shape polling goroutine (~60 Hz, sends over priority ctrlCh)
	go func() {
		ticker := time.NewTicker(cursorPollInterval)
		defer ticker.Stop()
		lastCSS := ""
		for {
			select {
			case <-streamCtx.Done():
				return
			case <-ticker.C:
				css := cursor.GetCSS()
				if css == lastCSS {
					continue
				}
				lastCSS = css
				msg, _ := json.Marshal(map[string]string{"type": "cursor", "css": css})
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
