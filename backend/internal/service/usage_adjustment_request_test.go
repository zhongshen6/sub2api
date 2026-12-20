package service

import (
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestUsageAdjustmentLotteryBoundariesAndSharedDecision(t *testing.T) {
	cfg := testUsageAdjustmentConfig()
	cfg.UsageAdjustments.Rules[0].CacheZeroProbability = 0.05
	body := []byte(`{"usage":{"input_tokens":1000,"output_tokens":5,"input_tokens_details":{"cached_tokens":800}}}`)
	for _, sample := range []float64{0, 0.049999, 0.05, 0.99} {
		state := &usageAdjustmentRequest{settings: cfg.GetUsageAdjustments(), sample: sample}
		want := 800
		if sample < 0.05 {
			want = 0
		}
		// Repeated frames and deferred billing use one captured draw.
		for i := 0; i < 5; i++ {
			response := AdjustOpenAIUsageJSON(cfg, "gpt-test", "/v1/responses", 1, 1, body, state)
			require.Equal(t, int64(want), gjson.GetBytes(response, "usage.input_tokens_details.cached_tokens").Int())
			usage := OpenAIUsage{InputTokens: 1000, CacheReadInputTokens: 800, OutputTokens: 5}
			ApplyConfiguredUsageAdjustment(cfg, "gpt-test", "/v1/responses", 1, 1, &usage, UsageAdjustmentBilling, state)
			require.Equal(t, want, usage.CacheReadInputTokens)
			require.Equal(t, 1000, usage.InputTokens)
			if want == 800 {
				require.Equal(t, string(body), string(response))
			}
		}
	}
}

func TestUsageAdjustmentFivePercentQuantiles(t *testing.T) {
	cfg := testUsageAdjustmentConfig()
	cfg.UsageAdjustments.Rules[0].CacheZeroProbability = 0.05
	hits := 0
	// Deterministic quantiles verify 1/20 without a flaky statistical assertion.
	for i := 0; i < 10000; i++ {
		state := &usageAdjustmentRequest{settings: cfg.GetUsageAdjustments(), sample: float64(i) / 10000}
		usage := OpenAIUsage{InputTokens: 1000, CacheReadInputTokens: 800}
		ApplyConfiguredUsageAdjustment(cfg, "gpt-test", "/v1/responses", 0, 0, &usage, UsageAdjustmentBilling, state)
		if usage.CacheReadInputTokens == 0 {
			hits++
		}
	}
	require.Equal(t, 500, hits)
}

func TestUsageAdjustmentSnapshotSurvivesRuleChangeAndNewTurn(t *testing.T) {
	cfg := testUsageAdjustmentConfig()
	svc := &OpenAIGatewayService{cfg: cfg}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	groupID := int64(7)
	c.Set("api_key", &APIKey{ID: 9, GroupID: &groupID})
	cfg.UsageAdjustments.Rules[0].GroupID = groupID
	first := svc.BeginUsageAdjustment(c, "gpt-client-alias")
	require.Same(t, first, svc.BeginUsageAdjustment(c, "mapped-model"))
	cfg.SetUsageAdjustments(config.UsageAdjustmentConfig{})
	response := svc.adjustUsageJSON(c, "mapped-model", "/v1/responses", []byte(`{"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":800}}}`))
	require.Zero(t, gjson.GetBytes(response, "usage.input_tokens_details.cached_tokens").Int())
	// The WebSocket turn boundary replaces the state; an earlier billing task
	// still owns its first-turn pointer and cannot observe the next turn's rule.
	c.Set(usageAdjustmentRequestKey, nil)
	second := svc.BeginUsageAdjustment(c, "gpt-next")
	require.NotSame(t, first, second)
	require.False(t, second.settings.Enabled)
	require.True(t, first.settings.Enabled)
}

func TestUsageAdjustmentBillingCopiesRawAndPerTurnUsage(t *testing.T) {
	cfg := testUsageAdjustmentConfig()
	state := &usageAdjustmentRequest{settings: cfg.GetUsageAdjustments()}
	raw := &OpenAIForwardResult{usageAdjustment: state,
		Usage:      OpenAIUsage{InputTokens: 1000, CacheReadInputTokens: 800, OutputTokens: 5},
		TurnUsages: []OpenAIUsage{{InputTokens: 600, CacheReadInputTokens: 500, OutputTokens: 3}, {InputTokens: 400, CacheReadInputTokens: 300, OutputTokens: 2}},
	}
	for i := 0; i < 2; i++ {
		adjusted := adjustedOpenAIResultForBilling(cfg, "gpt-test", "/v1/responses", 0, 0, raw)
		require.Zero(t, adjusted.Usage.CacheReadInputTokens)
		require.Equal(t, 1000, adjusted.Usage.InputTokens)
		for _, turn := range adjusted.TurnUsages {
			require.Zero(t, turn.CacheReadInputTokens)
		}
		require.Equal(t, 800, raw.Usage.CacheReadInputTokens)
		require.Equal(t, 500, raw.TurnUsages[0].CacheReadInputTokens)
	}
}

func TestUsageAdjustmentUntouchedFramesKeepTheirBytes(t *testing.T) {
	cfg := testUsageAdjustmentConfig()
	frames := "event: response.output_text.delta\r\ndata:{\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\r\n\r\ndata: [DONE]\r\n\r\n"
	require.Equal(t, frames, AdjustOpenAIUsageSSE(cfg, "gpt-test", "/v1/responses", 0, 0, frames))
	cfg.UsageAdjustments.Rules[0].CacheZeroProbability = 0
	body := []byte(`{ "usage" : { "input_tokens": 1000, "input_tokens_details": {"cached_tokens":800} } }`)
	require.Equal(t, body, AdjustOpenAIUsageJSON(cfg, "gpt-test", "/v1/responses", 0, 0, body))
}
