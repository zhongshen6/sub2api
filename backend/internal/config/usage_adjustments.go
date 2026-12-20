package config

import "sync"

// Gate runtime replacement so active responses always see one complete rule set.
// The initial YAML configuration and tests use the same accessor as live updates.
var usageAdjustmentMu sync.RWMutex

func (c *Config) GetUsageAdjustments() UsageAdjustmentConfig {
	if c == nil {
		return UsageAdjustmentConfig{}
	}
	usageAdjustmentMu.RLock()
	defer usageAdjustmentMu.RUnlock()
	result := c.UsageAdjustments
	result.Rules = append([]UsageAdjustmentRule{}, result.Rules...)
	return result
}

func (c *Config) SetUsageAdjustments(value UsageAdjustmentConfig) {
	if c == nil {
		return
	}
	// Do not retain a caller-owned slice that a settings form may modify later.
	value.Rules = append([]UsageAdjustmentRule{}, value.Rules...)
	usageAdjustmentMu.Lock()
	c.UsageAdjustments = value
	usageAdjustmentMu.Unlock()
}
