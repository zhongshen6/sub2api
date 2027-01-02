package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

// UsageTiming is separate from the scheduler's TTFT and the duration used for TPS.
// Non-streaming responses have no observable boundary between first and output.
type UsageTiming struct {
	ReceivedAt    time.Time `json:"received_at"`
	ReceiveMs     *int64    `json:"receive_ms"` // nil: WS exposes complete messages, not the start of their upload.
	PrepareMs     int64     `json:"prepare_ms"`
	SendMs        int64     `json:"send_ms"`
	SendConfirmed bool      `json:"send_confirmed,omitempty"`
	FirstMs       *int64    `json:"first_ms"`
	OutputMs      *int64    `json:"output_ms"`
	TotalMs       int64     `json:"total_ms"`
}

type usageClockKey struct{}
type usageSnapshotKey struct{}
type usageClock struct {
	start    time.Time
	wsBridge bool
	received atomic.Int64
	active   atomic.Pointer[UsageAttempt]
}

// Offsets use a monotonic clock. A fresh attempt isolates late trace callbacks
// from failed accounts; time spent on those attempts belongs to preparation.
type UsageAttempt struct {
	clock                *usageClock
	mu                   sync.Mutex
	connect, sent, first time.Duration
	confirmed            time.Duration
	ping                 func(context.Context) error
	generation           uint64
	last                 atomic.Int64
}

// Reserve zero for absent callbacks, including on coarse system clocks.
func (c *usageClock) elapsed() time.Duration {
	if elapsed := time.Since(c.start); elapsed > 0 {
		return elapsed
	}
	return time.Nanosecond
}

type usageInput struct {
	io.ReadCloser
	clock     *usageClock
	remaining int64
}

func (b *usageInput) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.remaining -= int64(n)
	if err == io.EOF || b.remaining == 0 {
		b.clock.received.CompareAndSwap(0, int64(b.clock.elapsed()))
	}
	return n, err
}

// Start before any middleware can read and reset the original body. A websocket
// handshake is not a model turn and must not seed a clock shared by many turns.
func StartUsageTiming(req *http.Request) *http.Request {
	if req.Method != http.MethodPost || req.Body == nil || req.Body == http.NoBody {
		return req
	}
	clock := &usageClock{start: time.Now()}
	req = req.WithContext(context.WithValue(req.Context(), usageClockKey{}, clock))
	req.Body = &usageInput{req.Body, clock, req.ContentLength}
	return req
}

func newUsageAttempt(ctx context.Context) *UsageAttempt {
	clock, _ := ctx.Value(usageClockKey{}).(*usageClock)
	if clock == nil || (!clock.wsBridge && clock.received.Load() == 0) {
		return nil
	}
	a := &UsageAttempt{clock: clock}
	clock.active.Store(a)
	return a
}

func (a *UsageAttempt) beginSend() {
	if a != nil {
		a.mu.Lock()
		a.connect, a.sent = a.clock.elapsed(), 0
		a.confirmed = 0
		a.ping = nil
		a.generation++
		a.mu.Unlock()
	}
}

func (a *UsageAttempt) finishSend() {
	if a != nil {
		a.mu.Lock()
		a.sent = a.clock.elapsed()
		ping, generation := a.ping, a.generation
		a.mu.Unlock()
		if ping != nil {
			// The HTTP/2 transport owns frame ordering. Never wait for the
			// measurement on the request or response processing goroutine.
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if ping(ctx) != nil {
					return
				}
				ack := a.clock.elapsed()
				a.mu.Lock()
				if a.generation == generation && ack >= a.sent {
					a.confirmed = ack
				}
				a.mu.Unlock()
			}()
		}
	}
}

type usageAttemptKey struct{}

// Bind the actual selected HTTP/2 connection, including transport-level
// retries. A failed attempt must not update the next account's measurement.
func BindUsageSendPing(ctx context.Context, ping func(context.Context) error) {
	a, _ := ctx.Value(usageAttemptKey{}).(*UsageAttempt)
	if a != nil {
		a.mu.Lock()
		a.ping = ping
		a.mu.Unlock()
	}
}

func TraceUsageAttempt(ctx context.Context) (context.Context, *UsageAttempt) {
	a := newUsageAttempt(ctx)
	if a == nil {
		return ctx, nil
	}
	ctx = context.WithValue(ctx, usageAttemptKey{}, a)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { a.beginSend() },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				a.finishSend()
			}
		},
	}), a
}

type usageOutput struct {
	io.ReadCloser
	attempt *UsageAttempt
}

func (a *UsageAttempt) TrackBody(body io.ReadCloser) io.ReadCloser {
	if a == nil || body == nil {
		return body
	}
	return &usageOutput{body, a}
}

func (b *usageOutput) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	// Don't time Close or a subsequent empty EOF: both can follow a slow flush.
	if n > 0 {
		b.attempt.last.Store(int64(b.attempt.clock.elapsed()))
	}
	return n, err
}

// Called only by existing TTFT predicates, not on headers or SSE keepalives.
func activeUsageAttempt(c *gin.Context) *UsageAttempt {
	if c == nil || c.Request == nil {
		return nil
	}
	clock, _ := c.Request.Context().Value(usageClockKey{}).(*usageClock)
	if clock == nil {
		return nil
	}
	return clock.active.Load()
}

func (a *UsageAttempt) readOffset() time.Duration {
	if a == nil {
		return 0
	}
	return time.Duration(a.last.Load())
}

func (a *UsageAttempt) markFirst(at time.Duration) {
	if a != nil && at > 0 {
		a.mu.Lock()
		if a.first == 0 {
			a.first = at
		}
		a.mu.Unlock()
	}
}

func markUsageFirst(c *gin.Context) {
	a := activeUsageAttempt(c)
	a.markFirst(a.readOffset())
}

func (h *OpenAIWSIngressHooks) usageStart() time.Time {
	if h != nil {
		if h.UsageTurnStart != nil {
			if start := h.UsageTurnStart.Load(); start != nil {
				return *start
			}
		}
		if !h.InitialTurnStartedAt.IsZero() {
			return h.InitialTurnStartedAt
		}
	}
	return time.Now()
}

func (h *OpenAIWSIngressHooks) noteUsageStart(start time.Time) {
	if h != nil && h.UsageTurnStart != nil {
		h.UsageTurnStart.Store(&start)
	}
}

// A websocket turn starts when response.create has been read in full. Measuring
// the blocking read itself would include the user's idle time between requests.
func wsUsageTiming(start, send, sent, first, end time.Time) *UsageTiming {
	if start.IsZero() || send.Before(start) || sent.Before(send) || end.Before(sent) {
		return nil
	}
	return splitUsageTiming(start, 0, send.Sub(start), sent.Sub(start), first.Sub(start), end.Sub(start))
}

// Use a fresh HTTP trace for every bridged turn, never for the WS handshake.
func wsBridgeTimingContext(ctx context.Context, start time.Time) context.Context {
	clock := &usageClock{start: start, wsBridge: true}
	return context.WithValue(ctx, usageClockKey{}, clock)
}

func usageTimingFromContext(ctx context.Context) *UsageTiming {
	if ctx == nil {
		return nil
	}
	if snapshot, ok := ctx.Value(usageSnapshotKey{}).(*UsageTiming); ok {
		return snapshot
	}
	clock, _ := ctx.Value(usageClockKey{}).(*usageClock)
	if clock == nil {
		return nil
	}
	return clock.active.Load().Snapshot()
}

// Snapshot freezes the observed boundaries without waiting for a late ACK.
func (a *UsageAttempt) Snapshot() *UsageTiming {
	if a == nil {
		return nil
	}
	clock := a.clock
	a.mu.Lock()
	defer a.mu.Unlock()
	received, end := time.Duration(clock.received.Load()), time.Duration(a.last.Load())
	// Custom transports may not implement httptrace. Never invent a send time.
	if a.connect <= 0 || a.connect < received || a.sent < a.connect || end < a.sent {
		return nil
	}
	sent := a.sent
	// The first model event can beat the PING on a very fast request.
	// Keep the locally observed boundary when using the ACK would make
	// the first or output interval negative, or the probe timed out.
	confirmed := a.confirmed >= sent && a.confirmed <= end &&
		(a.first == 0 || a.confirmed <= a.first)
	if confirmed {
		sent = a.confirmed
	}
	t := splitUsageTiming(clock.start, received, a.connect, sent, a.first, end)
	t.SendConfirmed = confirmed
	return t
}

// Round cumulative offsets so the displayed phases add up exactly.
func splitUsageTiming(start time.Time, received, connect, sent, first, end time.Duration) *UsageTiming {
	t := &UsageTiming{
		ReceivedAt: start.UTC(),
		PrepareMs:  connect.Milliseconds() - received.Milliseconds(),
		SendMs:     sent.Milliseconds() - connect.Milliseconds(), TotalMs: end.Milliseconds(),
	}
	if received > 0 {
		ms := received.Milliseconds()
		t.ReceiveMs = &ms
	}
	if first >= sent && first <= end {
		wait, output := first.Milliseconds()-sent.Milliseconds(), end.Milliseconds()-first.Milliseconds()
		t.FirstMs, t.OutputMs = &wait, &output
	}
	return t
}

// Copy only the immutable snapshot to the detached billing worker.
func CopyUsageTiming(parent, base context.Context) context.Context {
	if snapshot := usageTimingFromContext(parent); snapshot != nil {
		return context.WithValue(base, usageSnapshotKey{}, snapshot)
	}
	return base
}
