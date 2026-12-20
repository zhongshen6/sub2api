package service

import (
	"encoding/json"
	"math"
	"path"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

// UsageAdjustmentTarget identifies the consumer of the adjusted usage.
type UsageAdjustmentTarget string

const (
	UsageAdjustmentBilling  UsageAdjustmentTarget = "billing"
	UsageAdjustmentResponse UsageAdjustmentTarget = "response"
)

// ApplyConfiguredUsageAdjustment changes only the local usage view. It never
// changes the request sent to the provider or the provider's real bill.
func ApplyConfiguredUsageAdjustment(cfg *config.Config, model, endpoint string, apiKeyID, groupID int64, usage *OpenAIUsage, target UsageAdjustmentTarget) bool {
	settings := cfg.GetUsageAdjustments()
	if !settings.Enabled || usage == nil {
		return false
	}
	rule, ok := findUsageAdjustmentRule(settings.Rules, model, endpoint, apiKeyID, groupID, target)
	if !ok {
		return false
	}
	// Native OpenAI input_tokens already includes cached input. Move between
	// exclusive buckets, then restore the inclusive total expected by billing.
	totalInput := max(usage.InputTokens, 0)
	cached := min(max(usage.CacheReadInputTokens, 0), totalInput)
	input, cached, output := adjustUsageBuckets(totalInput-cached, cached, usage.OutputTokens, rule)
	usage.InputTokens, usage.CacheReadInputTokens, usage.OutputTokens = input+cached, cached, output
	return true
}

// AdjustOpenAIUsageSSE applies the same rule to JSON data frames in a streamed
// OpenAI response. Content and non-usage events pass through byte-for-byte.
func AdjustOpenAIUsageSSE(cfg *config.Config, model, endpoint string, apiKeyID, groupID int64, sse string) string {
	if !cfg.GetUsageAdjustments().Enabled || sse == "" {
		return sse
	}
	lines := strings.SplitAfter(sse, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		prefix := trimmed[:5]
		payload := strings.TrimSpace(trimmed[5:])
		if payload == "" || payload == "[DONE]" || !json.Valid([]byte(payload)) {
			continue
		}
		adjusted := AdjustOpenAIUsageJSON(cfg, model, endpoint, apiKeyID, groupID, []byte(payload))
		lineEnding := ""
		if strings.HasSuffix(line, "\r\n") {
			lineEnding = "\r\n"
		} else if strings.HasSuffix(line, "\n") {
			lineEnding = "\n"
		}
		lines[i] = prefix + " " + string(adjusted) + lineEnding
	}
	return strings.Join(lines, "")
}

// AdjustOpenAIUsageJSON applies the same rule to standard OpenAI usage JSON.
// input_tokens is the total prompt count, while cached_tokens is a detail; the
// cache-rate adjustment therefore keeps the total prompt count unchanged.
func AdjustOpenAIUsageJSON(cfg *config.Config, model, endpoint string, apiKeyID, groupID int64, body []byte) []byte {
	settings := cfg.GetUsageAdjustments()
	if !settings.Enabled || len(body) == 0 {
		return body
	}
	rule, ok := findUsageAdjustmentRule(settings.Rules, model, endpoint, apiKeyID, groupID, UsageAdjustmentResponse)
	if !ok {
		return body
	}
	var root map[string]any
	if json.Unmarshal(body, &root) != nil {
		return body
	}
	usage, ok := root["usage"].(map[string]any)
	if !ok {
		// Responses SSE terminal events nest usage inside response, unlike
		// Chat Completions chunks and ordinary non-streaming response bodies.
		if response, nested := root["response"].(map[string]any); nested {
			usage, ok = response["usage"].(map[string]any)
		}
	}
	if !ok {
		return body
	}
	inputField, outputField, detailsField := "prompt_tokens", "completion_tokens", "prompt_tokens_details"
	total, valid := integerJSONValue(usage[inputField])
	if !valid {
		inputField, outputField, detailsField = "input_tokens", "output_tokens", "input_tokens_details"
		total, valid = integerJSONValue(usage[inputField])
	}
	if !valid {
		return body
	}
	details, _ := usage[detailsField].(map[string]any)
	total = max(total, 0)
	cached := min(max(integerJSONValueOrZero(details["cached_tokens"]), 0), total)
	nextInput, nextCached, nextOutput := adjustUsageBuckets(total-cached, cached, integerJSONValueOrZero(usage[outputField]), rule)
	usage[inputField], usage[outputField] = nextInput+nextCached, nextOutput
	// A missing cache detail means zero cache, not that all adjustments should
	// be skipped. Only create the detail object if the rule introduces cache.
	if details != nil || nextCached > 0 {
		if details == nil {
			details = make(map[string]any)
			usage[detailsField] = details
		}
		details["cached_tokens"] = nextCached
	}
	if _, exists := usage["total_tokens"]; exists {
		usage["total_tokens"] = nextInput + nextCached + nextOutput
	}
	result, err := json.Marshal(root)
	if err != nil {
		return body
	}
	return result
}

func findUsageAdjustmentRule(rules []config.UsageAdjustmentRule, model, endpoint string, apiKeyID, groupID int64, target UsageAdjustmentTarget) (config.UsageAdjustmentRule, bool) {
	model = strings.TrimSpace(model)
	endpoint = strings.TrimSpace(endpoint)
	for _, rule := range rules {
		if target == UsageAdjustmentBilling && !rule.ApplyToBilling || target == UsageAdjustmentResponse && !rule.ApplyToResponse {
			continue
		}
		if rule.APIKeyID != 0 && rule.APIKeyID != apiKeyID || rule.GroupID != 0 && rule.GroupID != groupID {
			continue
		}
		if rule.Model != "" && !globMatches(rule.Model, model) || rule.InboundEndpoint != "" && !globMatches(rule.InboundEndpoint, endpoint) {
			continue
		}
		return rule, true
	}
	return config.UsageAdjustmentRule{}, false
}

func globMatches(pattern, value string) bool {
	matched, err := path.Match(strings.ToLower(strings.TrimSpace(pattern)), strings.ToLower(strings.TrimSpace(value)))
	return err == nil && matched
}

func adjustUsageBuckets(input, cache, output int, rule config.UsageAdjustmentRule) (int, int, int) {
	input = max(input, 0)
	cache = max(cache, 0)
	output = max(output, 0)
	if rule.CacheHitRateDelta < 0 {
		totalPrompt := input + cache
		move := int(math.Ceil(-rule.CacheHitRateDelta * float64(totalPrompt)))
		if move > cache {
			move = cache
		}
		input += move
		cache -= move
	}
	input = max(input+rule.InputAdd, 0)
	cache = max(cache+rule.CacheReadAdd, 0)
	output = max(output+rule.OutputAdd, 0)
	return input, cache, output
}

func integerJSONValue(value any) (int, bool) {
	switch n := value.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case json.Number:
		v, err := n.Int64()
		return int(v), err == nil
	default:
		return 0, false
	}
}

func integerJSONValueOrZero(value any) int {
	v, _ := integerJSONValue(value)
	return v
}
