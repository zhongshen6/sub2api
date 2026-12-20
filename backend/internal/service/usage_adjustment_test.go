package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func testUsageAdjustmentConfig() *config.Config {
	return &config.Config{UsageAdjustments: config.UsageAdjustmentConfig{
		Enabled: true,
		Rules: []config.UsageAdjustmentRule{{
			Name:                 "gpt cache penalty",
			Model:                "gpt-*",
			CacheZeroProbability: 1,
			ApplyToBilling:       true,
			ApplyToResponse:      true,
		}},
	}}
}

func TestApplyConfiguredUsageAdjustmentMovesCacheToInput(t *testing.T) {
	usage := OpenAIUsage{InputTokens: 1000, CacheReadInputTokens: 100, OutputTokens: 5}
	matched := ApplyConfiguredUsageAdjustment(testUsageAdjustmentConfig(), "gpt-6.3-astra", "/v1/responses", 1, 2, &usage, UsageAdjustmentBilling)
	require.True(t, matched)
	require.Equal(t, 1000, usage.InputTokens)
	require.Equal(t, 1000, usage.InputTokens-usage.CacheReadInputTokens)
	require.Zero(t, usage.CacheReadInputTokens)
	require.Equal(t, 5, usage.OutputTokens)
	require.Equal(t, 1000, usage.InputTokens)
}

func TestApplyConfiguredUsageAdjustmentClampsCacheAtZero(t *testing.T) {
	usage := OpenAIUsage{InputTokens: 1000, CacheReadInputTokens: 10}
	ApplyConfiguredUsageAdjustment(testUsageAdjustmentConfig(), "gpt-6.1-sol", "/v1/chat/completions", 1, 2, &usage, UsageAdjustmentBilling)
	require.Equal(t, 1000, usage.InputTokens)
	require.Zero(t, usage.CacheReadInputTokens)
}

func TestApplyConfiguredUsageAdjustmentDoesNotMatchOtherModels(t *testing.T) {
	usage := OpenAIUsage{InputTokens: 900, CacheReadInputTokens: 100}
	matched := ApplyConfiguredUsageAdjustment(testUsageAdjustmentConfig(), "deepseek-v4.1-flash", "/v1/responses", 1, 2, &usage, UsageAdjustmentBilling)
	require.False(t, matched)
	require.Equal(t, 900, usage.InputTokens)
	require.Equal(t, 100, usage.CacheReadInputTokens)
}

func TestAdjustOpenAIUsageJSONKeepsPromptTotal(t *testing.T) {
	body := []byte(`{"usage":{"input_tokens":1000,"output_tokens":5,"input_tokens_details":{"cached_tokens":100}}}`)
	adjusted := AdjustOpenAIUsageJSON(testUsageAdjustmentConfig(), "gpt-6.3-astra", "/v1/responses", 1, 2, body)
	var root map[string]any
	require.NoError(t, json.Unmarshal(adjusted, &root))
	usage, ok := root["usage"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, float64(1000), usage["input_tokens"])
	details, ok := usage["input_tokens_details"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, float64(0), details["cached_tokens"])
}

func TestCompareVersionsUnderstandsCustomBuilds(t *testing.T) {
	require.Equal(t, 1, compareVersions("0.2.30-custom.1", "0.2.30"))
	require.Equal(t, -1, compareVersions("0.2.30", "0.2.30-custom.1"))
	require.Equal(t, -1, compareVersions("0.2.30-custom.1", "0.2.30-custom.2"))
	require.Equal(t, -1, compareVersions("0.2.30-custom.1", "0.2.31"))
}

func TestAdjustOpenAIUsageJSONWithoutCacheDetails(t *testing.T) {
	cfg := testUsageAdjustmentConfig()
	cfg.UsageAdjustments.Rules[0].InputAdd = 10
	cfg.UsageAdjustments.Rules[0].OutputAdd = 2
	for _, body := range []string{
		`{"usage":{"input_tokens":100,"output_tokens":5,"total_tokens":105}}`,
		`{"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105}}`,
	} {
		var root struct {
			Usage map[string]float64 `json:"usage"`
		}
		adjusted := AdjustOpenAIUsageJSON(cfg, "gpt-test", "/v1/responses", 1, 1, []byte(body))
		require.NoError(t, json.Unmarshal(adjusted, &root))
		require.Equal(t, float64(117), root.Usage["total_tokens"])
	}
}

func TestAdjustOpenAIUsageSSENestedResponse(t *testing.T) {
	frame := "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":1000,\"output_tokens\":5,\"input_tokens_details\":{\"cached_tokens\":100}}}}\n\n"
	adjusted := AdjustOpenAIUsageSSE(testUsageAdjustmentConfig(), "gpt-test", "/v1/responses", 1, 1, frame)
	var event struct {
		Response struct {
			Usage struct {
				Input   int `json:"input_tokens"`
				Details struct {
					Cache int `json:"cached_tokens"`
				} `json:"input_tokens_details"`
			} `json:"usage"`
		} `json:"response"`
	}
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(adjusted, "data: "))), &event))
	require.Equal(t, 1000, event.Response.Usage.Input)
	require.Zero(t, event.Response.Usage.Details.Cache)
}
