package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	openaiwsv2 "github.com/Wei-Shaw/sub2api/internal/service/openai_ws_v2"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Exercise the bridge with the same trace and body wrapper as the real transport.
type timedBridgeUpstream struct{ *httpUpstreamRecorder }

func (u *timedBridgeUpstream) Do(req *http.Request, proxy string, account int64, limit int) (*http.Response, error) {
	_, attempt := TraceUsageAttempt(req.Context())
	attempt.beginSend()
	resp, err := u.httpUpstreamRecorder.Do(req, proxy, account, limit)
	if err == nil {
		attempt.finishSend()
		resp.Body = attempt.TrackBody(resp.Body)
	}
	return resp, err
}

func TestUsageTimingWSRetryAndStaleWrite(t *testing.T) {
	start := time.Now()
	after := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	// A second lease is acquired after failed attempts; only that send is measured.
	got := wsUsageTiming(start, after(80), after(90), after(130), after(200))
	require.NotNil(t, got)
	require.Nil(t, got.ReceiveMs)
	require.Equal(t, int64(80), got.PrepareMs)
	require.Equal(t, int64(10), got.SendMs)
	require.Equal(t, int64(40), *got.FirstMs)
	require.Equal(t, int64(70), *got.OutputMs)
	require.Equal(t, int64(200), got.TotalMs)

	conn := &openAIWSPassthroughFirstOutputFrameConn{}
	first := 50
	turn := openaiwsv2.RelayTurnResult{StartedAt: after(300), Duration: 100 * time.Millisecond, FirstTokenMs: &first}
	require.Nil(t, conn.usageTiming(turn, turn.StartedAt, time.Time{}))
	conn.lastSend.Store(&wsTurnSend{start: after(80), sent: after(90)})
	require.Nil(t, conn.usageTiming(turn, turn.StartedAt, time.Time{}))
	conn.lastSend.Store(&wsTurnSend{start: after(312), sent: after(320)})
	got = conn.usageTiming(turn, turn.StartedAt, time.Time{})
	require.NotNil(t, got)
	require.Equal(t, int64(12), got.PrepareMs)
	require.Equal(t, int64(8), got.SendMs)
	require.Equal(t, int64(30), *got.FirstMs)
	require.Equal(t, int64(50), *got.OutputMs)
}

func TestUsageTimingStream(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		name := "responses"
		if passthrough {
			name = "passthrough"
		}
		t.Run(name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = StartUsageTiming(httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader("{}")))
			ctx := c.Request.Context()
			time.Sleep(10 * time.Millisecond)
			_, err := io.ReadAll(c.Request.Body)
			require.NoError(t, err)

			// A late callback on a failed account must not overwrite the next send.
			failed, _ := TraceUsageAttempt(ctx)
			trace := httptrace.ContextClientTrace(failed)
			trace.GetConn("failed")
			time.Sleep(12 * time.Millisecond)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				controller := http.NewResponseController(w)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"response.created\"}\n\n")
				if err := controller.Flush(); err != nil {
					t.Errorf("flush response.created: %v", err)
					return
				}
				time.Sleep(25 * time.Millisecond)
				_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
				if err := controller.Flush(); err != nil {
					t.Errorf("flush first token: %v", err)
					return
				}
				time.Sleep(25 * time.Millisecond)
				_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_test\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
			}))
			defer upstream.Close()
			out, a := TraceUsageAttempt(ctx)
			reader, writer := io.Pipe()
			go func() {
				defer func() { _ = writer.Close() }()
				_, _ = io.WriteString(writer, "{")
				time.Sleep(15 * time.Millisecond)
				_, _ = io.WriteString(writer, "}")
			}()
			req, err := http.NewRequestWithContext(out, http.MethodPost, upstream.URL, reader)
			require.NoError(t, err)
			resp, err := upstream.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			resp.Body = a.TrackBody(resp.Body)
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			account := &Account{ID: 1, Platform: PlatformOpenAI}
			if passthrough {
				_, err = svc.handleStreamingResponsePassthrough(ctx, resp, c, account, time.Now(), "test", "test")
			} else {
				_, err = svc.handleStreamingResponse(ctx, resp, c, account, time.Now(), "test", "test")
			}
			require.NoError(t, err)
			trace.WroteRequest(httptrace.WroteRequestInfo{})
			got := usageTimingFromContext(ctx)
			require.NotNil(t, got)
			require.NotNil(t, got.FirstMs)
			require.NotNil(t, got.OutputMs)
			require.NotNil(t, got.ReceiveMs)
			require.GreaterOrEqual(t, *got.ReceiveMs, int64(9))
			require.GreaterOrEqual(t, got.PrepareMs, int64(11))
			require.GreaterOrEqual(t, got.SendMs, int64(14))
			require.GreaterOrEqual(t, *got.FirstMs, int64(24))
			require.GreaterOrEqual(t, *got.OutputMs, int64(24))
			require.Equal(t, got.TotalMs, *got.ReceiveMs+got.PrepareMs+got.SendMs+*got.FirstMs+*got.OutputMs)

			// Neither a slow final client flush nor queueing the worker extends T5.
			time.Sleep(20 * time.Millisecond)
			worker := CopyUsageTiming(CopyUsageTiming(ctx, context.Background()), context.Background())
			require.Equal(t, got, usageTimingFromContext(worker))
			require.Nil(t, worker.Value(usageClockKey{}))
		})
	}
}

func TestUsageTimingMissingBoundaries(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	req.ContentLength = -1
	req = StartUsageTiming(req)
	ctx := req.Context()
	require.Nil(t, newUsageAttempt(ctx))
	_, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	out, a := TraceUsageAttempt(ctx)
	trace := httptrace.ContextClientTrace(out)
	require.NotNil(t, trace)
	trace.GetConn("upstream")
	trace.WroteRequest(httptrace.WroteRequestInfo{Err: io.ErrClosedPipe})
	require.Nil(t, usageTimingFromContext(ctx))
	trace.GetConn("retry")
	trace.WroteRequest(httptrace.WroteRequestInfo{})
	body := a.TrackBody(io.NopCloser(strings.NewReader("{}")))
	_, err = io.ReadAll(body)
	require.NoError(t, err)
	got := usageTimingFromContext(ctx)
	require.NotNil(t, got)
	require.Nil(t, got.FirstMs)
	require.Nil(t, got.OutputMs)
	require.Nil(t, usageTimingFromContext(StartUsageTiming(httptest.NewRequest(http.MethodGet, "/responses", nil)).Context()))
}

func TestUsageTimingSendConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ackDelay time.Duration
		retry    bool
		wantAck  bool
	}{
		{"confirmed", 100 * time.Millisecond, false, true},
		{"first_before_ack", 300 * time.Millisecond, false, false},
		{"stale_retry", 100 * time.Millisecond, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				req := StartUsageTiming(httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader("{}")))
				_, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				ctx, a := TraceUsageAttempt(req.Context())
				trace := httptrace.ContextClientTrace(ctx)
				time.Sleep(time.Millisecond)
				trace.GetConn("upstream")
				BindUsageSendPing(ctx, func(context.Context) error {
					time.Sleep(tc.ackDelay)
					return nil
				})
				time.Sleep(10 * time.Millisecond)
				trace.WroteRequest(httptrace.WroteRequestInfo{})
				if tc.retry {
					time.Sleep(20 * time.Millisecond)
					trace.GetConn("retry")
					time.Sleep(10 * time.Millisecond)
					trace.WroteRequest(httptrace.WroteRequestInfo{})
				}
				time.Sleep(200 * time.Millisecond)
				a.markFirst(a.clock.elapsed())
				time.Sleep(100 * time.Millisecond)
				_, err = io.ReadAll(a.TrackBody(io.NopCloser(strings.NewReader("response"))))
				require.NoError(t, err)
				got := usageTimingFromContext(req.Context())
				require.NotNil(t, got)
				require.Equal(t, tc.wantAck, got.SendConfirmed)
				wantSend := int64(10)
				if tc.wantAck {
					wantSend += tc.ackDelay.Milliseconds()
				}
				require.Equal(t, wantSend, got.SendMs)
				require.Equal(t, got.TotalMs, *got.ReceiveMs+got.PrepareMs+got.SendMs+*got.FirstMs+*got.OutputMs)
			})
		})
	}
}
