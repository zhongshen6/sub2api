//go:build unit

package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestUsageAdjustmentNativeResponsesAndBillingAgree(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		for _, mode := range []string{"json", "sse", "buffered-sse"} {
			for _, hit := range []bool{false, true} {
				t.Run(fmt.Sprintf("passthrough=%t/%s/hit=%t", passthrough, mode, hit), func(t *testing.T) {
					response := `{"id":"resp_cache","model":"gpt-5.4","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1000,"output_tokens":5,"total_tokens":1005,"input_tokens_details":{"cached_tokens":800}}}`
					upstreamBody, contentType := response, "application/json"
					if mode != "json" {
						upstreamBody = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
							"data: {\"type\":\"response.completed\",\"response\":" + response + "}\n\n"
						contentType = "text/event-stream"
					}
					upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200,
						Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(upstreamBody))}}
					svc := newOpenAIImageGenerationControlTestService(upstream)
					settings := testUsageAdjustmentConfig().GetUsageAdjustments()
					if !hit {
						settings.Rules[0].CacheZeroProbability = 0
					}
					svc.cfg.SetUsageAdjustments(settings)
					c, recorder := newOpenAIImageGenerationControlTestContext(false, "unit-test-agent/1.0")
					account := newOpenAIImageGenerationControlTestAccount()
					if passthrough {
						account.Extra = map[string]any{"openai_passthrough": true}
					}
					body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","input":"hello","stream":%t}`, mode == "sse"))
					result, err := svc.Forward(context.Background(), c, account, body)
					require.NoError(t, err)
					require.NotNil(t, result.usageAdjustment)
					require.Equal(t, 800, result.Usage.CacheReadInputTokens, "provider observations must remain raw")
					usage := gjson.GetBytes(recorder.Body.Bytes(), "usage")
					if mode == "sse" {
						for _, line := range strings.Split(recorder.Body.String(), "\n") {
							if strings.HasPrefix(line, "data:") {
								candidate := gjson.Get(strings.TrimSpace(strings.TrimPrefix(line, "data:")), "response.usage")
								if candidate.Exists() {
									usage = candidate
								}
							}
						}
					}
					require.True(t, usage.Exists(), recorder.Body.String())
					wantCache := 800
					if hit {
						wantCache = 0
					}
					require.Equal(t, int64(wantCache), usage.Get("input_tokens_details.cached_tokens").Int())
					require.Equal(t, int64(1000), usage.Get("input_tokens").Int())

					// RecordUsage runs with a different service/current config, as an
					// async task can run after an administrator changes the live rule.
					logs := &openAIRecordUsageLogRepoStub{inserted: true}
					billing := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
					billingSvc := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, billing, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
					err = billingSvc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: result,
						APIKey: &APIKey{ID: 1001, Group: &Group{RateMultiplier: 1}}, User: &User{ID: 2001}, Account: &Account{ID: 777, Platform: PlatformOpenAI},
						InboundEndpoint: "/v1/responses"})
					require.NoError(t, err)
					require.Equal(t, wantCache, logs.lastLog.CacheReadTokens)
					require.Equal(t, 1000-wantCache, logs.lastLog.InputTokens)
					expected := expectedOpenAICost(t, billingSvc, "gpt-5.4", OpenAIUsage{InputTokens: 1000, CacheReadInputTokens: wantCache, OutputTokens: 5}, billingSvc.cfg.Default.RateMultiplier)
					require.InDelta(t, expected.ActualCost, logs.lastLog.ActualCost, 1e-12)
					require.Equal(t, 800, result.Usage.CacheReadInputTokens)
				})
			}
		}
	}
}

func TestUsageAdjustmentRawChatCompletionsUsesRequestSnapshot(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			response := `{"id":"chatcmpl_cache","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":5,"total_tokens":1005,"prompt_tokens_details":{"cached_tokens":800}}}`
			contentType := "application/json"
			if stream {
				response = "data: " + response + "\n\ndata: [DONE]\n\n"
				contentType = "text/event-stream"
			}
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(response))}}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			svc.cfg.SetUsageAdjustments(testUsageAdjustmentConfig().GetUsageAdjustments())
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			result, err := svc.forwardAsRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(), []byte(fmt.Sprintf(`{"model":"gpt-5.4","stream":%t,"messages":[{"role":"user","content":"hello"}]}`, stream)), "")
			require.NoError(t, err)
			require.NotNil(t, result.usageAdjustment)
			require.Equal(t, 800, result.Usage.CacheReadInputTokens)
			body := writer.Body.String()
			if stream {
				body = strings.TrimSpace(strings.Split(strings.TrimPrefix(body, "data: "), "\n")[0])
			}
			require.Zero(t, gjson.Get(body, "usage.prompt_tokens_details.cached_tokens").Int())
			require.Equal(t, int64(1000), gjson.Get(body, "usage.prompt_tokens").Int())
		})
	}
}
