package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func customRetryTestContext(t *testing.T) (*gin.Context, *ErrorPassthroughService) {
	t.Helper()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	svc := &ErrorPassthroughService{}
	svc.setLocalCache([]*model.ErrorPassthroughRule{{ID: 1, Name: "retry", Enabled: true, ErrorCodes: []int{400, 502, 503}, MatchMode: "any", Platforms: []string{"openai"}, RetryNextAccount: true, MaxChannels: 3, PassthroughCode: true, PassthroughBody: true}})
	BindErrorPassthroughService(c, svc)
	return c, svc
}

func customRoutingTestAccount(id int64, base string, priority int) Account {
	return Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: priority, Credentials: map[string]any{"base_url": base, "api_key": "test"}}
}

func TestCustomRoutingRetryBudgetUsesDistinctChannels(t *testing.T) {
	// Matching 400 and 5xx failures share one bounded request-local budget.
	c, _ := customRetryTestContext(t)
	for i, code := range []int{400, 502, 503} {
		account := customRoutingTestAccount(int64(i+1), "https://"+[]string{"one", "two", "three"}[i]+".example/v1", 0)
		err := configuredUpstreamRetryError(c, &account, code, http.Header{}, []byte(`{"error":{"message":"provider failure"}}`))
		require.NotNil(t, err)
		require.Equal(t, code, err.StatusCode)
		require.Equal(t, i < 2, err.ShouldRetryNextAccount())
		require.False(t, err.RetryableOnSameAccount)
		require.True(t, configuredChannelRetryExcluded(c.Request.Context(), &account))
		require.True(t, account.Schedulable)
		require.Equal(t, StatusActive, account.Status)
		require.False(t, c.Writer.Written(), "intermediate errors must not reach the client")
	}
}

func TestCustomRoutingRetryNormalizesEndpointAndKeepsSnapshot(t *testing.T) {
	// Changing the key or adding /v1 must not manufacture another channel.
	c, svc := customRetryTestContext(t)
	first := customRoutingTestAccount(1, "https://ONE.example/v1/", 0)
	sibling := customRoutingTestAccount(2, "https://one.example", 0)
	other := customRoutingTestAccount(3, "https://other.example/v1", 0)
	require.Equal(t, openAIUpstreamChannelKey(&first), openAIUpstreamChannelKey(&sibling))
	require.NotNil(t, configuredUpstreamRetryError(c, &first, 400, nil, []byte(`{"error":{"message":"bad input"}}`)))
	require.True(t, configuredChannelRetryExcluded(c.Request.Context(), &sibling))
	require.False(t, configuredChannelRetryExcluded(c.Request.Context(), &other))
	// An administrator changing rules must not change an already-running budget.
	svc.setLocalCache([]*model.ErrorPassthroughRule{})
	require.NotNil(t, configuredUpstreamRetryRule(c, &other, 503, nil))
	independent, _ := customRetryTestContext(t)
	require.False(t, configuredChannelRetryExcluded(independent.Request.Context(), &first))
}

func TestCustomRoutingRetryMatchesStreamErrorsAndOptOut(t *testing.T) {
	// SSE semantic status takes precedence over its successful HTTP envelope.
	c, _ := customRetryTestContext(t)
	account := customRoutingTestAccount(1, "https://one.example", 0)
	body := []byte(`{"type":"response.failed","response":{"error":{"status_code":400,"type":"invalid_request_error","message":"invalid schema"}}}`)
	require.True(t, openAIStreamFailureShouldFailover(c, &account, body, "invalid schema", false))
	require.Nil(t, configuredUpstreamRetryRule(c, &account, 429, nil))
	other, _ := gin.CreateTestContext(httptest.NewRecorder())
	other.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	require.Nil(t, configuredUpstreamRetryError(other, &account, 400, nil, body))
}

func TestCustomRoutingNativeCompactHonorsAccountFlagWithoutRemapping(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	account := customRoutingTestAccount(1, "https://one.example", 0)
	account.Extra = map[string]any{"openai_compact_mode": "force_off", "openai_compact_supported": true}
	account.Credentials["compact_model_mapping"] = map[string]any{"gpt-6.1-sol": "legacy-only"}
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "gpt-6.1-sol"}
	scheduler := &defaultOpenAIAccountScheduler{}
	// An ordinary request containing old compaction history has no capability gate.
	require.False(t, requiresOpenAICompactCapability(c.Request.Context(), false))
	MarkOpenAINativeCompactionV2(c)
	require.True(t, requiresOpenAICompactCapability(c.Request.Context(), false))
	ok, reason := scheduler.isAccountRequestCompatibleReason(c.Request.Context(), &account, req)
	require.False(t, ok)
	require.Equal(t, "compact_unsupported", reason)
	require.False(t, req.RequireCompact, "native compaction must not opt into legacy model mapping")
	require.Equal(t, "gpt-6.1-sol", resolveOpenAIAccountUpstreamModelForRequest(&account, req.RequestedModel, false))
	account.Extra["openai_compact_mode"] = "force_on"
	ok, _ = scheduler.isAccountRequestCompatibleReason(c.Request.Context(), &account, req)
	require.True(t, ok)
}

func TestCustomRoutingStickyYieldsToHigherPriorityOnly(t *testing.T) {
	// Rate-limited leaders and same-priority peers must not destroy useful affinity.
	low := customRoutingTestAccount(1, "https://low.example", 8)
	high := customRoutingTestAccount(2, "https://high.example", 6)
	repo := schedulerTestOpenAIAccountRepo{accounts: []Account{low, high}}
	svc := &OpenAIGatewayService{accountRepo: repo, cfg: &config.Config{}}
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "gpt-6.1-sol"}
	require.True(t, svc.openAIStickyHasHigherPriorityCandidate(context.Background(), &low, req))
	repo.accounts[1].Priority = 8
	require.False(t, svc.openAIStickyHasHigherPriorityCandidate(context.Background(), &low, req))
	repo.accounts[1].Priority = 6
	until := time.Now().Add(time.Hour)
	repo.accounts[1].RateLimitResetAt = &until
	require.False(t, svc.openAIStickyHasHigherPriorityCandidate(context.Background(), &low, req))
	repo.accounts[1].RateLimitResetAt = nil
	req.DisableStickyEscape = true
	require.False(t, svc.openAIStickyHasHigherPriorityCandidate(context.Background(), &low, req), "task owners remain pinned")
}

func TestCustomRoutingWeightedStickyCannotJumpPriority(t *testing.T) {
	// Even a large score or session bonus cannot jump an available priority tier.
	high := customRoutingTestAccount(1, "https://high.example", 1)
	low := customRoutingTestAccount(2, "https://low.example", 9)
	scheduler := &defaultOpenAIAccountScheduler{}
	plan := openAIAccountLoadPlan{topK: 2, candidates: []openAIAccountCandidateScore{{account: &low, score: 100}, {account: &high, score: 1}}}
	order := scheduler.buildOpenAISelectionOrder(OpenAIAccountScheduleRequest{StickyWeighted: true, StickyAccountID: low.ID}, plan)
	require.Len(t, order, 2)
	require.Equal(t, high.ID, order[0].account.ID)
}

func TestCustomRoutingForwardWithholdsConfiguredHTTPFailures(t *testing.T) {
	// Exercise the real Forward branches, not just the isolated rule matcher.
	for _, passthrough := range []bool{false, true} {
		for _, status := range []int{400, 502, 503} {
			t.Run(fmt.Sprintf("passthrough=%t/status=%d", passthrough, status), func(t *testing.T) {
				c, _ := customRetryTestContext(t)
				body := []byte(`{"model":"gpt-6.1-sol","stream":false,"input":[{"role":"user","content":"hello"}]}`)
				c.Request.Body = io.NopCloser(bytes.NewReader(body))
				upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"provider failure"}}`))}}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				account := customRoutingTestAccount(1, "https://one.example", 0)
				account.Extra = map[string]any{"openai_passthrough": passthrough, "openai_responses_supported": true}
				_, err := svc.Forward(c.Request.Context(), c, &account, body)
				var failover *UpstreamFailoverError
				require.True(t, errors.As(err, &failover), "%v", err)
				require.Equal(t, ConfiguredUpstreamRetryReason, failover.Reason)
				require.Equal(t, status, failover.StatusCode)
				require.False(t, c.Writer.Written())
			})
		}
	}
}

func TestCustomRoutingForwardRetriesFailedStreamOnlyBeforeOutput(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, hasOutput := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%t/output=%t", passthrough, hasOutput), func(t *testing.T) {
				c, _ := customRetryTestContext(t)
				body := []byte(`{"model":"gpt-6.1-sol","stream":true,"input":[{"role":"user","content":"hello"}]}`)
				c.Request.Body = io.NopCloser(bytes.NewReader(body))
				stream := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_test\",\"output\":[]}}\n\n"
				if hasOutput {
					stream += "data: {\"type\":\"response.output_text.delta\",\"delta\":\"visible text\"}\n\n"
				}
				stream += "data: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_test\",\"status\":\"failed\",\"output\":[],\"error\":{\"status_code\":400,\"type\":\"invalid_request_error\",\"message\":\"invalid schema\"}}}\n\n"
				upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				account := customRoutingTestAccount(1, "https://one.example", 0)
				account.Extra = map[string]any{"openai_passthrough": passthrough, "openai_responses_supported": true}
				_, err := svc.Forward(c.Request.Context(), c, &account, body)
				require.Error(t, err)
				var failover *UpstreamFailoverError
				if !hasOutput {
					require.True(t, errors.As(err, &failover), "%v", err)
					require.Equal(t, ConfiguredUpstreamRetryReason, failover.Reason)
					require.False(t, c.Writer.Written())
				} else {
					// A completed preamble is replayable; actual response content is not.
					require.False(t, errors.As(err, &failover) && failover.Reason == ConfiguredUpstreamRetryReason)
				}
			})
		}
	}
}
