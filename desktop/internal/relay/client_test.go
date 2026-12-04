package relay

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestPipeMonitorDisabledUntilFirstAck(t *testing.T) {
	var idrs atomic.Int32
	pm := newPipeMonitor(func() { idrs.Add(1) })
	t0 := time.Now()
	pm.onProbeSent(1, t0)
	if pm.shouldDropFrame(t0.Add(2 * time.Second)) {
		t.Fatalf("expected legacy clients without v_ack not to pause")
	}
}

func TestPipeMonitorCongestionPauseAndIDRResume(t *testing.T) {
	var idrs atomic.Int32
	pm := newPipeMonitor(func() { idrs.Add(1) })
	t0 := time.Now()

	// Establish baseline RTT = 40ms
	pm.onProbeSent(1, t0)
	pm.onAck(1, 0, t0.Add(40*time.Millisecond))
	if pm.shouldDropFrame(t0.Add(50 * time.Millisecond)) {
		t.Fatalf("unexpected pause on healthy connection")
	}

	// Simulate tunnel stalling > minRTT + maxQueueDelay (~420ms)
	pm.onProbeSent(2, t0.Add(100*time.Millisecond))
	if !pm.shouldDropFrame(t0.Add(600 * time.Millisecond)) {
		t.Fatalf("expected pause when oldest unacked probe stalls in tunnel")
	}

	// Ack returns once backlog finishes draining -> clears pause after hold and fires IDR
	pm.onAck(2, 0, t0.Add(800*time.Millisecond))
	if pm.shouldDropFrame(t0.Add(801 * time.Millisecond)) {
		t.Fatalf("expected pause to clear after probes drained past hold window")
	}
	if idrs.Load() == 0 {
		t.Fatalf("expected RequestIDR callback on recovery")
	}
}

func TestPipeMonitorDecoderBacklogPause(t *testing.T) {
	var idrs atomic.Int32
	pm := newPipeMonitor(func() { idrs.Add(1) })
	t0 := time.Now()

	pm.onProbeSent(1, t0)
	pm.onAck(1, 6, t0.Add(30*time.Millisecond))
	if !pm.shouldDropFrame(t0.Add(40 * time.Millisecond)) {
		t.Fatalf("expected pause when browser VideoDecoder queue builds up")
	}
}
