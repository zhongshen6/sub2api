package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	settingAccountTestPrompt = "custom_account_test_prompt"
	settingUsageAdjustments  = "custom_usage_adjustments"
)

// GetAccountTestPrompt shares the persisted text across native admin probes.
// Media tests retain their own prompts; callers apply this only to text tests.
func (s *SettingService) GetAccountTestPrompt(ctx context.Context) string {
	if s != nil && s.settingRepo != nil {
		value, err := s.settingRepo.GetValue(ctx, settingAccountTestPrompt)
		if err == nil && strings.TrimSpace(value) != "" {
			return value
		}
	}
	return "hi"
}

func (s *SettingService) SetAccountTestPrompt(ctx context.Context, prompt string) error {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" || utf8.RuneCountInString(prompt) > 4096 {
		return infraerrors.BadRequest("INVALID_TEST_PROMPT", "prompt must contain 1 to 4096 characters")
	}
	return s.settingRepo.SetMultiple(ctx, map[string]string{settingAccountTestPrompt: prompt})
}

func (s *SettingService) GetUsageAdjustments() config.UsageAdjustmentConfig {
	return s.cfg.GetUsageAdjustments()
}

func validateUsageAdjustments(value config.UsageAdjustmentConfig) error {
	if len(value.Rules) > 100 {
		return fmt.Errorf("at most 100 adjustment rules are allowed")
	}
	for i, rule := range value.Rules {
		if strings.TrimSpace(rule.Model) == "" {
			return fmt.Errorf("rule %d: model pattern is required", i+1)
		}
		// Invalid glob expressions must fail at save time, not silently miss traffic.
		for _, pattern := range []string{rule.Model, rule.InboundEndpoint} {
			if _, err := path.Match(pattern, ""); err != nil {
				return fmt.Errorf("rule %d: invalid matching pattern", i+1)
			}
		}
		if math.IsNaN(rule.CacheZeroProbability) || math.IsInf(rule.CacheZeroProbability, 0) || rule.CacheZeroProbability < 0 || rule.CacheZeroProbability > 1 {
			return fmt.Errorf("rule %d: cache zero probability must be between 0 and 100 percent", i+1)
		}
		if rule.APIKeyID < 0 || rule.GroupID < 0 {
			return fmt.Errorf("rule %d: key and group IDs cannot be negative", i+1)
		}
		for _, delta := range []int{rule.InputAdd, rule.OutputAdd, rule.CacheReadAdd} {
			if delta < -1000000000 || delta > 1000000000 {
				return fmt.Errorf("rule %d: token adjustment exceeds supported range", i+1)
			}
		}
	}
	return nil
}

func (s *SettingService) SetUsageAdjustments(ctx context.Context, value config.UsageAdjustmentConfig) error {
	if err := validateUsageAdjustments(value); err != nil {
		return infraerrors.BadRequest("INVALID_USAGE_ADJUSTMENT", err.Error())
	}
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	// Persist first so a database failure never leaves an unsaved live rule set.
	if err := s.settingRepo.SetMultiple(ctx, map[string]string{settingUsageAdjustments: string(body)}); err != nil {
		return err
	}
	s.cfg.SetUsageAdjustments(value)
	return nil
}

// LoadUsageAdjustments restores saved overrides before the gateway accepts work.
// An absent key leaves the YAML/default rules intact, including an empty rule list.
func (s *SettingService) LoadUsageAdjustments(ctx context.Context) error {
	values, err := s.settingRepo.GetMultiple(ctx, []string{settingUsageAdjustments})
	if err != nil {
		return err
	}
	if raw := values[settingUsageAdjustments]; raw != "" {
		var value config.UsageAdjustmentConfig
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			return err
		}
		if err := validateUsageAdjustments(value); err != nil {
			return err
		}
		s.cfg.SetUsageAdjustments(value)
	}
	return nil
}
