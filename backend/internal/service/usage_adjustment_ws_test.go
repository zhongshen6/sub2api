//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestUsageAdjustmentWebSocketPassthroughKeepsSeparateTurnDraws(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(context.Canceled)
	upstream := newStagedPassthroughConn()
	cfg := passthroughLifecycleConfig()
	settings := testUsageAdjustmentConfig().GetUsageAdjustments()
	cfg.SetUsageAdjustments(settings)
	svc := newPassthroughLifecycleService(cfg, upstream)
	results := make(chan *OpenAIForwardResult, 2)
	server, _ := startPassthroughLifecycleServerWithHooks(t, ctx, svc, passthroughLifecycleAccount(), func(*gin.Context) *OpenAIWSIngressHooks {
		return &OpenAIWSIngressHooks{AfterTurn: func(_ int, result *OpenAIForwardResult, err error) {
			if err == nil && result != nil {
				results <- result
			}
		}}
	})
	defer server.Close()
	client := dialPassthroughLifecycleClient(t, server)
	defer func() { _ = client.CloseNow() }()
	for turn := 0; turn < 2; turn++ {
		if turn > 0 {
			writeCtx, stop := context.WithTimeout(ctx, 3*time.Second)
			err := client.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"next"}`))
			stop()
			require.NoError(t, err)
		}
		request := requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
		require.Equal(t, "response.create", gjson.GetBytes(request, "type").String())
		// Change the live rule after forwarding. This response and its bill must
		// still use the captured turn's rule, while the next turn uses the update.
		settings.Rules[0].CacheZeroProbability = float64(turn)
		cfg.SetUsageAdjustments(settings)
		upstream.Send(fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_lottery_%d","model":"gpt-5.1","usage":{"input_tokens":1000,"output_tokens":5,"input_tokens_details":{"cached_tokens":800}}}}`, turn))
		response, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
		require.NoError(t, err)
		want := 0
		if turn > 0 {
			want = 800
		}
		require.Equal(t, int64(want), gjson.GetBytes(response, "response.usage.input_tokens_details.cached_tokens").Int())
		select {
		case result := <-results:
			require.NotNil(t, result.usageAdjustment)
			require.Equal(t, 800, result.Usage.CacheReadInputTokens)
			bill := adjustedOpenAIResultForBilling(cfg, "gpt-5.1", "/v1/responses", 0, 0, result)
			require.Equal(t, want, bill.Usage.CacheReadInputTokens)
		case <-time.After(3 * time.Second):
			t.Fatal("missing completed turn billing result")
		}
	}
}
