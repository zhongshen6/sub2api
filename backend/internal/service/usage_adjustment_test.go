package service

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func testUsageAdjustmentConfig() *config.Config {
	return &config.Config{UsageAdjustments: config.UsageAdjustmentConfig{
		Enabled: true,
		Rules: []config.UsageAdjustmentRule{{
			Name:              "gpt cache penalty",
			Model:             "gpt-*",
			CacheHitRateDelta: -0.02,
			ApplyToBilling:    true,
			ApplyToResponse:   true,
		}},
	}}
}

func TestApplyConfiguredUsageAdjustmentMovesCacheToInput(t *testing.T) {
	usage := OpenAIUsage{InputTokens: 1000, CacheReadInputTokens: 100, OutputTokens: 5}
	matched := ApplyConfiguredUsageAdjustment(testUsageAdjustmentConfig(), "gpt-6.3-astra", "/v1/responses", 1, 2, &usage, UsageAdjustmentBilling)
	require.True(t, matched)
	require.Equal(t, 1000, usage.InputTokens)
	require.Equal(t, 920, usage.InputTokens-usage.CacheReadInputTokens)
	require.Equal(t, 80, usage.CacheReadInputTokens)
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
	usage := root["usage"].(map[string]any)
	require.Equal(t, float64(1000), usage["input_tokens"])
	require.Equal(t, float64(80), usage["input_tokens_details"].(map[string]any)["cached_tokens"])
}

func TestCompareVersionsUnderstandsCustomBuilds(t *testing.T) {
	require.Equal(t, 1, compareVersions("0.2.30-custom.1", "0.2.30"))
	require.Equal(t, -1, compareVersions("0.2.30", "0.2.30-custom.1"))
	require.Equal(t, -1, compareVersions("0.2.30-custom.1", "0.2.30-custom.2"))
	require.Equal(t, -1, compareVersions("0.2.30-custom.1", "0.2.31"))
}
