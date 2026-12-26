package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// IntelligenceAccount is a secret-free account projection for external diagnostics.
// Test questions, grading, media adaptation and records belong to that service.
type IntelligenceAccount struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Provider       string    `json:"provider"`
	Source         string    `json:"source"`
	Email          string    `json:"email,omitempty"`
	ProviderName   string    `json:"provider_name,omitempty"`
	PlanType       string    `json:"plan_type,omitempty"`
	Priority       int       `json:"priority"`
	Disabled       bool      `json:"disabled"`
	Unavailable    bool      `json:"unavailable,omitempty"`
	StatusMessage  string    `json:"status_message,omitempty"`
	NextRetryAfter time.Time `json:"next_retry_after,omitzero"`
	CodexProtocol  bool      `json:"codex_protocol"`
}

type IntelligenceResponse struct {
	Body       []byte `json:"body"`
	StatusCode int    `json:"status_code"`
}

// Original UI metadata is projected from native accounts without exposing keys,
// refresh tokens, access tokens, or an alternate account configuration database.
func (s *AccountTestService) IntelligenceAccounts(parent context.Context) ([]IntelligenceAccount, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	accounts, err := s.accountRepo.ListByPlatform(ctx, PlatformOpenAI)
	if err != nil {
		return nil, err
	}
	result := make([]IntelligenceAccount, 0, len(accounts))
	for i := range accounts {
		account := &accounts[i]
		entry := IntelligenceAccount{
			ID: strconv.FormatInt(account.ID, 10), Name: account.Name,
			Provider: "codex", Source: "auth_files", Email: account.GetCredential("email"),
			Priority: account.Priority, Disabled: !account.Schedulable,
			PlanType:      account.GetCredential("plan_type"),
			CodexProtocol: account.UsesOpenAICodexProtocol(),
		}
		if entry.PlanType == "" {
			entry.PlanType, _ = account.Extra["plan_type"].(string)
		}
		if account.IsOpenAIApiKey() {
			entry.Provider, entry.Source, entry.ProviderName = "openai", "ai_providers", account.Name
		}
		if !entry.Disabled && !account.IsSchedulable() {
			entry.Unavailable = true
			entry.StatusMessage = account.ErrorMessage
			if entry.StatusMessage == "" {
				entry.StatusMessage = account.TempUnschedulableReason
			}
			if entry.StatusMessage == "" {
				entry.StatusMessage = account.Status
			}
			for _, until := range []*time.Time{account.RateLimitResetAt, account.OverloadUntil, account.TempUnschedulableUntil} {
				if until != nil && until.After(entry.NextRetryAfter) && until.After(time.Now()) {
					entry.NextRetryAfter = *until
				}
			}
		}
		result = append(result, entry)
	}
	return result, nil
}

// Native forwarding owns model mapping, OAuth renewal, proxies and protocol
// handling. No loopback caller key or plugin-owned provider client is involved.
func (s *AccountTestService) ExecuteIntelligenceRequest(ctx context.Context, id string, body []byte, headers http.Header) (IntelligenceResponse, error) {
	accountID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return IntelligenceResponse{StatusCode: 400}, err
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return IntelligenceResponse{StatusCode: 404}, err
	}
	if !account.IsOpenAI() || !account.Schedulable || account.Status != StatusActive {
		return IntelligenceResponse{StatusCode: 400}, fmt.Errorf("account is disabled or unavailable")
	}
	if s.openaiGatewayService == nil {
		return IntelligenceResponse{StatusCode: 503}, fmt.Errorf("native OpenAI forwarding is unavailable")
	}
	capture := &intelligenceResponseCapture{header: make(http.Header)}
	c, _ := gin.CreateTestContext(capture)
	c.Request, err = http.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", bytes.NewReader(body))
	if err != nil {
		return IntelligenceResponse{StatusCode: 400}, err
	}
	c.Request.Header = headers.Clone()
	c.Request.Header.Set("Content-Type", "application/json")
	_, forwardErr := s.openaiGatewayService.Forward(ctx, c, account, body)
	status := capture.status
	if status == 0 {
		status = http.StatusOK
	}
	if capture.overflow {
		return IntelligenceResponse{StatusCode: 502}, fmt.Errorf("intelligence response exceeds 8 MiB")
	}
	if forwardErr != nil {
		var failover *UpstreamFailoverError
		if errors.As(forwardErr, &failover) {
			status = failover.StatusCode
		} else if status < 400 {
			status = 502
		}
		return IntelligenceResponse{StatusCode: status, Body: capture.body.Bytes()}, forwardErr
	}
	if status >= 400 {
		return IntelligenceResponse{StatusCode: status, Body: capture.body.Bytes()}, fmt.Errorf("HTTP %d: %s", status, truncateForLog(capture.body.Bytes(), 500))
	}
	return IntelligenceResponse{StatusCode: status, Body: capture.body.Bytes()}, nil
}

// Only synthetic diagnostic responses are buffered; production request bodies
// and responses never pass through this capture or its bounded allocation.
type intelligenceResponseCapture struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	overflow bool
}

func (w *intelligenceResponseCapture) Header() http.Header { return w.header }
func (w *intelligenceResponseCapture) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *intelligenceResponseCapture) Flush() { w.WriteHeader(http.StatusOK) }
func (w *intelligenceResponseCapture) Write(body []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if w.body.Len()+len(body) > 8<<20 {
		w.overflow = true
		return 0, io.ErrShortWrite
	}
	return w.body.Write(body)
}

// Model discovery uses the same native account clients as account management.
func (s *AccountTestService) IntelligenceModels(ctx context.Context, accountID string) (json.RawMessage, error) {
	var result any
	if accountID != "" {
		id, err := strconv.ParseInt(accountID, 10, 64)
		if err != nil {
			return nil, err
		}
		account, err := s.accountRepo.GetByID(ctx, id)
		if err != nil || account == nil || !account.IsOpenAI() {
			return nil, fmt.Errorf("OpenAI account not found")
		}
		models, err := s.FetchOpenAIAccountModels(ctx, account)
		if err != nil {
			return nil, err
		}
		result = map[string]any{"models": models}
	} else {
		accounts, err := s.accountRepo.ListByPlatform(ctx, PlatformOpenAI)
		if err != nil {
			return nil, err
		}
		ids := make(map[string]bool)
		data := make([]map[string]string, 0)
		add := func(id string) {
			if id != "" && id != "*" && !strings.ContainsAny(id, "*?[") && !ids[id] {
				ids[id] = true
				data = append(data, map[string]string{"id": id})
			}
		}
		for i := range accounts {
			for alias := range accounts[i].GetModelMapping() {
				add(alias)
			}
		}
		for i := range accounts {
			if !accounts[i].IsActive() {
				continue
			}
			models, err := s.FetchOpenAIAccountModels(ctx, &accounts[i])
			if err != nil {
				continue
			}
			for _, model := range models {
				add(model.ID)
			}
			break
		}
		result = map[string]any{"data": data}
	}
	encoded, err := json.Marshal(result)
	return encoded, err
}
