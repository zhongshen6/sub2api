//go:build http2legacy

package repository

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// This test is mandatory with the release build tag. If x/net removes the
// compatibility hook, the upstream-sync check must fail, not silently skip.
func TestBuildUpstreamTransport_SendConfirmation(t *testing.T) {
	for _, delay := range []time.Duration{25 * time.Millisecond, -1} {
		synctest.Test(t, func(t *testing.T) {
			tr, pool, err := buildUpstreamTransportWithSendPing(http2KeepAliveTestPoolSettings(), nil, upstreamProtocolModeOpenAIH2)
			require.NoError(t, err)
			require.NotNil(t, pool)
			clientConn, serverConn := net.Pipe()
			defer func() { _ = clientConn.Close(); _ = serverConn.Close() }()
			probe := make(chan bool, 1)
			done := make(chan error, 1)
			go func() {
				done <- serveHTTP2PingTestPeer(serverConn, delay, 100*time.Millisecond, false, probe)
			}()
			tr.Protocols.SetHTTP1(false)
			tr.Protocols.SetUnencryptedHTTP2(true)
			tr.DialContext = func(context.Context, string, string) (net.Conn, error) {
				return clientConn, nil
			}
			incoming, err := http.NewRequest(http.MethodPost, "http://local.test/v1/responses", strings.NewReader("{}"))
			require.NoError(t, err)
			incoming = service.StartUsageTiming(incoming)
			_, err = io.ReadAll(incoming.Body)
			require.NoError(t, err)
			ctx, attempt := service.TraceUsageAttempt(incoming.Context())
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/v1/responses", strings.NewReader(`{"stream":true}`))
			require.NoError(t, err)
			started := time.Now()
			resp, err := (&http.Client{Transport: tr}).Do(req)
			require.NoError(t, err)
			resp.Body = attempt.TrackBody(resp.Body)
			data, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, "data: [DONE]\n\n", string(data))
			require.Equal(t, 100*time.Millisecond, time.Since(started))
			timing := attempt.Snapshot()
			require.NotNil(t, timing)
			require.Equal(t, delay >= 0, timing.SendConfirmed)
			if delay >= 0 {
				require.GreaterOrEqual(t, timing.SendMs, delay.Milliseconds())
			}
			select {
			case afterBody := <-probe:
				require.True(t, afterBody, "PING must follow END_STREAM")
			default:
				t.Fatal("no request-confirmation PING observed")
			}
			// Even a missing ACK cannot delay the successful response.
			_ = clientConn.Close()
			_ = serverConn.Close()
			<-done
		})
	}
}
