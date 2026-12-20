package service

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"path"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
)

const usageAdjustmentRequestKey = "custom_usage_adjustment_request"

// One immutable draw and rule snapshot belong to one downstream request, not
// to each SSE frame, upstream retry, or asynchronous billing invocation.
type usageAdjustmentRequest struct {
	settings          config.UsageAdjustmentConfig
	sample            float64
	model, endpoint   string
	apiKeyID, groupID int64
}

func (s *OpenAIGatewayService) BeginUsageAdjustment(c *gin.Context, model string) *usageAdjustmentRequest {
	if c == nil {
		return usageAdjustmentState(s.cfg, nil)
	}
	if current, ok := c.Get(usageAdjustmentRequestKey); ok {
		if state, valid := current.(*usageAdjustmentRequest); valid && state != nil {
			return state
		}
	}
	state := s.newUsageAdjustmentRequest(c, model)
	c.Set(usageAdjustmentRequestKey, state)
	return state
}

func (s *OpenAIGatewayService) newUsageAdjustmentRequest(c *gin.Context, model string) *usageAdjustmentRequest {
	endpoint := ""
	if c.Request != nil && c.Request.URL != nil {
		endpoint = c.Request.URL.Path
	}
	state := &usageAdjustmentRequest{settings: s.cfg.GetUsageAdjustments(), sample: rand.Float64(),
		model: model, endpoint: endpoint, apiKeyID: getAPIKeyIDFromContext(c), groupID: getOpenAIGroupIDFromContext(c)}
	return state
}

func usageAdjustmentState(cfg *config.Config, states []*usageAdjustmentRequest) *usageAdjustmentRequest {
	if len(states) > 0 && states[0] != nil {
		return states[0]
	}
	return &usageAdjustmentRequest{settings: cfg.GetUsageAdjustments(), sample: rand.Float64()}
}

func (state *usageAdjustmentRequest) rule(model, endpoint string, keyID, groupID int64, target UsageAdjustmentTarget) (config.UsageAdjustmentRule, bool) {
	if !state.settings.Enabled {
		return config.UsageAdjustmentRule{}, false
	}
	if state.model != "" {
		model, keyID, groupID = state.model, state.apiKeyID, state.groupID
		if state.endpoint != "" {
			endpoint = state.endpoint
		}
	}
	rule, ok := findUsageAdjustmentRule(state.settings.Rules, model, endpoint, keyID, groupID, target)
	// Turn the request-level lottery into a deterministic transformation. Both
	// response and billing then apply the same rule without drawing again.
	if state.sample >= rule.CacheZeroProbability {
		rule.CacheZeroProbability = 0
	}
	return rule, ok
}

func (s *OpenAIGatewayService) adjustUsageJSON(c *gin.Context, model, endpoint string, body []byte) []byte {
	return AdjustOpenAIUsageJSON(s.cfg, model, endpoint, 0, 0, body, s.BeginUsageAdjustment(c, model))
}

func (s *OpenAIGatewayService) adjustUsageSSE(c *gin.Context, model, endpoint, frame string) string {
	return AdjustOpenAIUsageSSE(s.cfg, model, endpoint, 0, 0, frame, s.BeginUsageAdjustment(c, model))
}

// Buffered Responses bridges can return either a JSON object or raw SSE.
func (s *OpenAIGatewayService) adjustUsageBody(c *gin.Context, model, endpoint string, body []byte) []byte {
	state := s.BeginUsageAdjustment(c, model)
	rule, ok := state.rule(model, endpoint, 0, 0, UsageAdjustmentResponse)
	if !ok || !usageRuleChangesTokens(rule) {
		return body
	}
	if json.Valid(body) {
		return s.adjustUsageJSON(c, model, endpoint, body)
	}
	return []byte(s.adjustUsageSSE(c, model, endpoint, string(body)))
}

// UsageAdjustmentTarget identifies the consumer of the adjusted usage.
type UsageAdjustmentTarget string

const (
	UsageAdjustmentBilling  UsageAdjustmentTarget = "billing"
	UsageAdjustmentResponse UsageAdjustmentTarget = "response"
)

// ApplyConfiguredUsageAdjustment changes only the local usage view. It never
// changes the request sent to the provider or the provider's real bill.
func ApplyConfiguredUsageAdjustment(cfg *config.Config, model, endpoint string, apiKeyID, groupID int64, usage *OpenAIUsage, target UsageAdjustmentTarget, states ...*usageAdjustmentRequest) bool {
	state := usageAdjustmentState(cfg, states)
	if usage == nil {
		return false
	}
	rule, ok := state.rule(model, endpoint, apiKeyID, groupID, target)
	if !ok {
		return false
	}
	applyUsageAdjustmentRule(usage, rule)
	return true
}

func applyUsageAdjustmentRule(usage *OpenAIUsage, rule config.UsageAdjustmentRule) {
	// Native OpenAI input_tokens already includes cached input. Move between
	// exclusive buckets, then restore the inclusive total expected by billing.
	totalInput := max(usage.InputTokens, 0)
	cached := min(max(usage.CacheReadInputTokens, 0), totalInput)
	input, cached, output := adjustUsageBuckets(totalInput-cached, cached, usage.OutputTokens, rule)
	usage.InputTokens, usage.CacheReadInputTokens, usage.OutputTokens = input+cached, cached, output
	if rule.CacheZeroProbability > 0 {
		usage.ImageCacheReadTokens = 0
	}
}

// Billing works on a private copy: repeated recording cannot subtract cache
// again, and upstream observations retain the provider's unmodified usage.
func adjustedOpenAIResultForBilling(cfg *config.Config, model, endpoint string, keyID, groupID int64, raw *OpenAIForwardResult) *OpenAIForwardResult {
	result := *raw
	state := usageAdjustmentState(cfg, []*usageAdjustmentRequest{raw.usageAdjustment})
	rule, ok := state.rule(model, endpoint, keyID, groupID, UsageAdjustmentBilling)
	if !ok {
		return &result
	}
	applyUsageAdjustmentRule(&result.Usage, rule)
	if len(raw.TurnUsages) > 0 {
		result.TurnUsages = append([]OpenAIUsage(nil), raw.TurnUsages...)
		for i := range result.TurnUsages {
			turnRule := rule
			// Fixed token additions belong to the request, not every tool turn.
			if i > 0 {
				turnRule.InputAdd, turnRule.OutputAdd, turnRule.CacheReadAdd = 0, 0, 0
			}
			applyUsageAdjustmentRule(&result.TurnUsages[i], turnRule)
		}
	}
	return &result
}

// AdjustOpenAIUsageSSE applies the same rule to JSON data frames in a streamed
// OpenAI response. Content and non-usage events pass through byte-for-byte.
func AdjustOpenAIUsageSSE(cfg *config.Config, model, endpoint string, apiKeyID, groupID int64, sse string, states ...*usageAdjustmentRequest) string {
	state := usageAdjustmentState(cfg, states)
	if !state.settings.Enabled || sse == "" {
		return sse
	}
	rule, ok := state.rule(model, endpoint, apiKeyID, groupID, UsageAdjustmentResponse)
	if !ok || !usageRuleChangesTokens(rule) {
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
		adjusted := AdjustOpenAIUsageJSON(cfg, model, endpoint, apiKeyID, groupID, []byte(payload), state)
		if bytes.Equal(adjusted, []byte(payload)) {
			continue
		}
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
// cache-zero adjustment therefore keeps the total prompt count unchanged.
func AdjustOpenAIUsageJSON(cfg *config.Config, model, endpoint string, apiKeyID, groupID int64, body []byte, states ...*usageAdjustmentRequest) []byte {
	state := usageAdjustmentState(cfg, states)
	if !state.settings.Enabled || len(body) == 0 {
		return body
	}
	rule, ok := state.rule(model, endpoint, apiKeyID, groupID, UsageAdjustmentResponse)
	if !ok {
		return body
	}
	// Most requests miss the lottery; return their original bytes without
	// parsing or rebuilding JSON. Content-only SSE events also stay untouched.
	if !usageRuleChangesTokens(rule) {
		return body
	}
	if !bytes.Contains(body, []byte(`"usage"`)) {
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
	if rule.CacheZeroProbability > 0 {
		input += cache
		cache = 0
	}
	input = max(input+rule.InputAdd, 0)
	cache = max(cache+rule.CacheReadAdd, 0)
	output = max(output+rule.OutputAdd, 0)
	return input, cache, output
}

func usageRuleChangesTokens(rule config.UsageAdjustmentRule) bool {
	return rule.CacheZeroProbability > 0 || rule.InputAdd != 0 || rule.OutputAdd != 0 || rule.CacheReadAdd != 0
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
