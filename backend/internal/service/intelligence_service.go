package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	candyeval "github.com/Wei-Shaw/sub2api/internal/candyeval"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const intelligenceManagementBase = "/v0/management/plugins/cpa-codex-candy-eval"

// Set only by authenticated in-process diagnostics, never by a client header.
const intelligenceCleanRequestKey = "intelligence_clean_request"

func (s *AccountTestService) initializeIntelligence() error {
	s.intelligenceOnce.Do(func() {
		base := strings.TrimSpace(os.Getenv("DATA_DIR"))
		if base == "" {
			base = "data"
		}
		s.intelligenceErr = candyeval.InitializeNative(filepath.Join(base, "intelligence", "state.json"), s.intelligenceCredentials, s.executeIntelligenceRequest)
	})
	return s.intelligenceErr
}

func (s *AccountTestService) IntelligenceUI() ([]byte, error) {
	return candyeval.NativeUI(), nil
}

// Original UI metadata is projected from native accounts without exposing keys,
// refresh tokens, access tokens, or an alternate account configuration database.
func (s *AccountTestService) intelligenceCredentials() ([]candyeval.NativeCredential, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	accounts, err := s.accountRepo.ListByPlatform(ctx, PlatformOpenAI)
	if err != nil {
		return nil, err
	}
	result := make([]candyeval.NativeCredential, 0, len(accounts))
	for i := range accounts {
		account := &accounts[i]
		entry := candyeval.NativeCredential{
			ID: strconv.FormatInt(account.ID, 10), Name: account.Name,
			Provider: "codex", Source: "auth_files", Email: account.GetCredential("email"),
			Priority: account.Priority, Disabled: !account.Schedulable,
			PlanType: account.GetCredential("plan_type"),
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
func (s *AccountTestService) executeIntelligenceRequest(ctx context.Context, id, model string, body []byte, headers http.Header) (candyeval.NativeResponse, error) {
	accountID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return candyeval.NativeResponse{StatusCode: 400}, err
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return candyeval.NativeResponse{StatusCode: 404}, err
	}
	if !account.IsOpenAI() || !account.Schedulable || account.Status != StatusActive {
		return candyeval.NativeResponse{StatusCode: 400}, fmt.Errorf("account is disabled or unavailable")
	}
	if s.openaiGatewayService == nil {
		return candyeval.NativeResponse{StatusCode: 503}, fmt.Errorf("native OpenAI forwarding is unavailable")
	}
	// OAuth uses a data-URL audio reference; public Responses API uses the
	// input_audio data/format object. Keep this adaptation inside diagnostics.
	if account.UsesOpenAICodexProtocol() {
		for i, item := range gjson.GetBytes(body, "input").Array() {
			for j, part := range item.Get("content").Array() {
				if part.Get("type").String() != "input_audio" || !part.Get("input_audio.data").Exists() {
					continue
				}
				format := part.Get("input_audio.format").String()
				mime := "audio/wav"
				if format == "mp3" {
					mime = "audio/mpeg"
				}
				path := fmt.Sprintf("input.%d.content.%d", i, j)
				body, err = sjson.SetBytes(body, path, map[string]any{"type": "input_audio", "audio_url": "data:" + mime + ";base64," + part.Get("input_audio.data").String()})
				if err != nil {
					return candyeval.NativeResponse{StatusCode: 400}, err
				}
			}
		}
	}
	capture := &intelligenceResponseCapture{header: make(http.Header)}
	c, _ := gin.CreateTestContext(capture)
	c.Set(intelligenceCleanRequestKey, true)
	c.Request, err = http.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", bytes.NewReader(body))
	if err != nil {
		return candyeval.NativeResponse{StatusCode: 400}, err
	}
	c.Request.Header = headers.Clone()
	c.Request.Header.Set("Content-Type", "application/json")
	_, forwardErr := s.openaiGatewayService.Forward(ctx, c, account, body)
	status := capture.status
	if status == 0 {
		status = http.StatusOK
	}
	if capture.overflow {
		return candyeval.NativeResponse{StatusCode: 502}, fmt.Errorf("intelligence response exceeds 8 MiB")
	}
	if forwardErr != nil {
		var failover *UpstreamFailoverError
		if errors.As(forwardErr, &failover) {
			status = failover.StatusCode
		} else if status < 400 {
			status = 502
		}
		return candyeval.NativeResponse{StatusCode: status, Body: capture.body.Bytes()}, forwardErr
	}
	if status >= 400 {
		return candyeval.NativeResponse{StatusCode: status}, fmt.Errorf("HTTP %d: %s", status, truncateForLog(capture.body.Bytes(), 500))
	}
	return candyeval.NativeResponse{StatusCode: status, Body: capture.body.Bytes()}, nil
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

func (s *AccountTestService) IntelligenceDispatch(ctx context.Context, method, path string, body json.RawMessage) (int, json.RawMessage, error) {
	if err := s.initializeIntelligence(); err != nil {
		return 500, nil, err
	}
	u, err := url.ParseRequestURI(path)
	if err != nil || u.IsAbs() || u.Host != "" {
		return 400, nil, fmt.Errorf("invalid intelligence request path")
	}
	if strings.HasPrefix(u.Path, intelligenceManagementBase+"/") {
		status, result := candyeval.DispatchNative(method, u.Path, u.Query(), body)
		return status, result, nil
	}
	if method != http.MethodGet {
		return 404, nil, fmt.Errorf("unsupported intelligence operation")
	}
	var result any
	switch u.Path {
	case "/v0/management/config":
		// The native account inventory already includes API accounts. The
		// original catalog sync therefore needs no provider credentials here.
		result = map[string]any{"api-keys": []string{}, "native": true}
	case "/v8/management/config/api-keys":
		result = map[string]any{"groups": []any{}}
	case "/v0/management/auth-files/models":
		id, err := strconv.ParseInt(u.Query().Get("name"), 10, 64)
		if err != nil {
			return 400, nil, err
		}
		account, err := s.accountRepo.GetByID(ctx, id)
		if err != nil || account == nil || !account.IsOpenAI() {
			return 404, nil, fmt.Errorf("OpenAI account not found")
		}
		models, err := s.FetchOpenAIAccountModels(ctx, account)
		if err != nil {
			return 502, nil, err
		}
		result = map[string]any{"models": models}
	case "/v1/models":
		accounts, err := s.accountRepo.ListByPlatform(ctx, PlatformOpenAI)
		if err != nil {
			return 500, nil, err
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
	default:
		return 404, nil, fmt.Errorf("unsupported intelligence resource")
	}
	encoded, err := json.Marshal(result)
	return 200, encoded, err
}
