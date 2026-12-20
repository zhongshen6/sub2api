//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// The repository stores exactly what a restart would read, independently of the
// live configuration pointer used while a request is executing.
type customGatewaySettingsRepo struct {
	SettingRepository
	values map[string]string
	fail   error
}

func (r *customGatewaySettingsRepo) GetValue(_ context.Context, key string) (string, error) {
	return r.values[key], r.fail
}
func (r *customGatewaySettingsRepo) GetMultiple(_ context.Context, _ []string) (map[string]string, error) {
	return r.values, r.fail
}
func (r *customGatewaySettingsRepo) SetMultiple(_ context.Context, values map[string]string) error {
	if r.fail != nil {
		return r.fail
	}
	for key, value := range values {
		r.values[key] = value
	}
	return nil
}

func TestCustomGatewayPromptPersists(t *testing.T) {
	ctx := context.Background()
	repo := &customGatewaySettingsRepo{values: map[string]string{}}
	svc := NewSettingService(repo, &config.Config{})
	require.Equal(t, "hi", svc.GetAccountTestPrompt(ctx))
	require.NoError(t, svc.SetAccountTestPrompt(ctx, "  ciallo  "))
	// A fresh service must read the saved value rather than a process-local draft.
	fresh := NewSettingService(repo, &config.Config{})
	require.Equal(t, "ciallo", fresh.GetAccountTestPrompt(ctx))
	require.Error(t, svc.SetAccountTestPrompt(ctx, "   "))
	require.Equal(t, "ciallo", fresh.GetAccountTestPrompt(ctx))
}

func TestCustomGatewayRulesPersistAndActivate(t *testing.T) {
	ctx := context.Background()
	repo := &customGatewaySettingsRepo{values: map[string]string{}}
	cfg := &config.Config{}
	svc := NewSettingService(repo, cfg)
	value := testUsageAdjustmentConfig().GetUsageAdjustments()
	require.NoError(t, svc.SetUsageAdjustments(ctx, value))
	usage := OpenAIUsage{InputTokens: 1000, CacheReadInputTokens: 100}
	require.True(t, ApplyConfiguredUsageAdjustment(cfg, "gpt-6.1-sol", "/v1/responses", 1, 1, &usage, UsageAdjustmentBilling))
	require.Zero(t, usage.CacheReadInputTokens)
	// Restart restores the database override before native forwarding starts.
	fresh := NewSettingService(repo, &config.Config{})
	require.NoError(t, fresh.LoadUsageAdjustments(ctx))
	require.Equal(t, value, fresh.GetUsageAdjustments())
	// An explicitly empty list must stay empty instead of restoring default rules.
	require.NoError(t, fresh.SetUsageAdjustments(ctx, config.UsageAdjustmentConfig{Enabled: true, Rules: []config.UsageAdjustmentRule{}}))
	require.NoError(t, svc.LoadUsageAdjustments(ctx))
	require.Empty(t, svc.GetUsageAdjustments().Rules)
}

func TestCustomGatewayFailedSaveDoesNotActivate(t *testing.T) {
	ctx := context.Background()
	cfg := testUsageAdjustmentConfig()
	repo := &customGatewaySettingsRepo{values: map[string]string{}, fail: errors.New("database unavailable")}
	svc := NewSettingService(repo, cfg)
	before := cfg.GetUsageAdjustments()
	require.Error(t, svc.SetUsageAdjustments(ctx, config.UsageAdjustmentConfig{}))
	require.Equal(t, before, cfg.GetUsageAdjustments())
}

func TestCustomGatewayRejectsInvalidRules(t *testing.T) {
	for _, change := range []func(*config.UsageAdjustmentRule){
		func(r *config.UsageAdjustmentRule) { r.Model = "[" },
		func(r *config.UsageAdjustmentRule) { r.Model = "" },
		func(r *config.UsageAdjustmentRule) { r.CacheZeroProbability = 1.01 },
		func(r *config.UsageAdjustmentRule) { r.CacheZeroProbability = -0.01 },
		func(r *config.UsageAdjustmentRule) { r.APIKeyID = -1 },
	} {
		value := testUsageAdjustmentConfig().GetUsageAdjustments()
		change(&value.Rules[0])
		require.Error(t, validateUsageAdjustments(value))
	}
}

func TestNativeAccountPromptPayloads(t *testing.T) {
	// Verify the actual provider-bound fields, not just the incoming admin body.
	for _, oauth := range []bool{false, true} {
		payload := createOpenAITestPayload("gpt-6.1-sol", oauth, "ciallo")
		input := payload["input"].([]map[string]any)
		require.Equal(t, "ciallo", input[0]["content"].([]map[string]any)[0]["text"])
		if oauth {
			require.Equal(t, false, payload["store"])
		}
	}
	account := &Account{Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://api.anthropic.com"}}
	payload, err := createClaudeAccountTestPayload(account, "claude-test", "ciallo")
	require.NoError(t, err)
	require.Equal(t, "ciallo", payload["messages"].([]map[string]any)[0]["content"])
	require.Equal(t, "hi", accountTestTextPrompt(" "))
}
