package service

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
)

const ConfiguredUpstreamRetryReason GatewayFailureReason = "configured_channel_retry"

type configuredChannelRetryKey struct{}

type configuredChannelRetryState struct {
	sync.RWMutex
	service *ErrorPassthroughService
	// Cache generations are immutable, so a live edit cannot change this request.
	rules       []*cachedPassthroughRule
	failed      map[string]struct{}
	maxChannels int
}

// Each request keeps its own rule snapshot and exclusions; accounts stay enabled.
func bindConfiguredChannelRetry(c *gin.Context, svc *ErrorPassthroughService) {
	if c == nil || c.Request == nil || svc == nil || configuredChannelRetryFromContext(c.Request.Context()) != nil {
		return
	}
	state := &configuredChannelRetryState{service: svc, rules: svc.getCachedRules(), failed: make(map[string]struct{})}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), configuredChannelRetryKey{}, state))
}

func configuredChannelRetryFromContext(ctx context.Context) *configuredChannelRetryState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(configuredChannelRetryKey{}).(*configuredChannelRetryState)
	return state
}

func openAIUpstreamChannelKey(account *Account) string {
	if account == nil {
		return ""
	}
	// API credentials sharing an endpoint are one channel, not independent retries.
	if account.IsOpenAIApiKey() {
		base := strings.TrimRight(strings.TrimSpace(account.GetCredential("base_url")), "/")
		if parsed, err := url.Parse(base); err == nil && parsed.Host != "" {
			return account.Platform + ":" + strings.ToLower(parsed.Scheme+"://"+parsed.Host) + strings.TrimSuffix(parsed.EscapedPath(), "/v1")
		}
	}
	// Native OAuth credentials are independently usable upstream accounts.
	return fmt.Sprintf("%s:account:%d", account.Platform, account.ID)
}

func configuredChannelRetryExcluded(ctx context.Context, account *Account) bool {
	state := configuredChannelRetryFromContext(ctx)
	if state == nil {
		return false
	}
	state.RLock()
	defer state.RUnlock()
	// Share the exclusion gate across sticky, load-balanced and fresh DB checks.
	_, excluded := state.failed[openAIUpstreamChannelKey(account)]
	return excluded
}

func configuredUpstreamRetryRule(c *gin.Context, account *Account, status int, body []byte) *model.ErrorPassthroughRule {
	if c == nil || c.Request == nil || account == nil {
		return nil
	}
	state := configuredChannelRetryFromContext(c.Request.Context())
	if state == nil {
		return nil
	}
	var lowerBody string
	var lowerBodyDone bool
	for _, rule := range state.rules {
		if !rule.Enabled || !rule.RetryNextAccount || slices.Contains(rule.lowerKeywords, compositeNoAvailableAccountsKeyword) {
			continue
		}
		if len(rule.lowerPlatforms) > 0 && !state.service.platformMatchesCached(rule, strings.ToLower(account.Platform)) {
			continue
		}
		if state.service.ruleMatchesOptimized(rule, status, body, &lowerBody, &lowerBodyDone) {
			// Response-only rules never suppress a lower-priority retry policy.
			return rule.ErrorPassthroughRule
		}
	}
	return nil
}

// Matching happens before any client-visible error or account-health side effects.
func configuredUpstreamRetryError(c *gin.Context, account *Account, status int, headers http.Header, body []byte) *UpstreamFailoverError {
	rule := configuredUpstreamRetryRule(c, account, status, body)
	if rule == nil {
		return nil
	}
	state := configuredChannelRetryFromContext(c.Request.Context())
	limit := rule.MaxChannels
	if limit < 2 || limit > 10 {
		limit = 3
	}
	state.Lock()
	// A sequence matching several rules may tighten, but never grow, its budget.
	if state.maxChannels == 0 || limit < state.maxChannels {
		state.maxChannels = limit
	}
	state.failed[openAIUpstreamChannelKey(account)] = struct{}{}
	// The first failed channel counts toward the administrator's total limit.
	exhausted := len(state.failed) >= state.maxChannels
	state.Unlock()
	action := NextAccountRetry
	if exhausted {
		action = NextAccountStop
	}
	message := sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(body))
	if message == "" {
		message = sanitizeUpstreamErrorMessage(extractOpenAISSEErrorMessage(body))
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
		UpstreamStatusCode: status, UpstreamRequestID: headers.Get("x-request-id"),
		Kind: "failover", Message: message,
	})
	return &UpstreamFailoverError{
		StatusCode: status, ResponseBody: body, ResponseHeaders: headers.Clone(),
		// Explicit policy retries bypass permanent credential-health dispositions.
		Reason: ConfiguredUpstreamRetryReason, Scope: GatewayFailureScopeRequest,
		RequestScopedTransient: true, NextAccountAction: action,
		ClientStatusCode: status, ClientMessage: message,
	}
}

// Stream policy only changes pre-output eligibility; emitted content is never replayed.
func openAIStreamFailureShouldFailover(c *gin.Context, account *Account, body []byte, message string, bareError bool) bool {
	if configuredUpstreamRetryRule(c, account, openAIStreamFailureStatus(body, message), body) != nil {
		return true
	}
	if bareError {
		return openAIStreamErrorEventShouldFailover(body, message)
	}
	return openAIStreamFailedEventShouldFailover(body, message)
}
