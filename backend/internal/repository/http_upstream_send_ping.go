package repository

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"golang.org/x/net/http2"
)

// The underlying no-dial pool still picks the connection and reserves its
// stream slot. The wrapper only attaches the public Ping method to the
// request's timing trace; it must never pick a second connection.
type sendPingPool struct {
	http2.ClientConnPool
	mu    sync.Mutex
	conns map[*http2.ClientConn]*sendPingState
}

type sendPingState struct {
	cc       *http2.ClientConn
	disabled atomic.Bool
	inFlight atomic.Int32
}

var errSendPingUnavailable = errors.New("upstream send confirmation unavailable")

func (p *sendPingState) ping(ctx context.Context) error {
	// A peer that never answers must not accumulate probes for its lifetime.
	// Limit outstanding probes on busy shared connections and stop probing
	// after a failed PING; the next connection starts with a clean state.
	if p.disabled.Load() {
		return errSendPingUnavailable
	}
	if p.inFlight.Add(1) > 16 {
		p.inFlight.Add(-1)
		return errSendPingUnavailable
	}
	defer p.inFlight.Add(-1)
	if err := p.cc.Ping(ctx); err != nil {
		p.disabled.Store(true)
		return err
	}
	return nil
}

func (p *sendPingPool) GetClientConn(req *http.Request, addr string) (*http2.ClientConn, error) {
	cc, err := p.ClientConnPool.GetClientConn(req, addr)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	state := p.conns[cc]
	if state == nil {
		state = &sendPingState{cc: cc}
		p.conns[cc] = state
	}
	p.mu.Unlock()
	service.BindUsageSendPing(req.Context(), state.ping)
	return cc, nil
}

func (p *sendPingPool) MarkDead(cc *http2.ClientConn) {
	p.ClientConnPool.MarkDead(cc)
	p.mu.Lock()
	delete(p.conns, cc)
	p.mu.Unlock()
}

// x/net's private idle-closer interface cannot be forwarded by an external
// pool wrapper. Close tracked connections when the owning entry is idle.
// Active entries keep the original idle lifetime and must not be interrupted.
func (p *sendPingPool) closeIdleEntry() {
	p.mu.Lock()
	conns := make([]*http2.ClientConn, 0, len(p.conns))
	for cc := range p.conns {
		conns = append(conns, cc)
	}
	p.mu.Unlock()
	// State and Close take the HTTP/2 connection's internal lock.
	for _, cc := range conns {
		state := cc.State()
		if state.StreamsActive == 0 && state.StreamsReserved == 0 && state.StreamsPending == 0 {
			_ = cc.Close()
		}
	}
}
