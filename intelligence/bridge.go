package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	candy "github.com/zhongshen6/sub2api-intelligence/internal/candyeval"
)

type sub2Bridge struct {
	baseURL         string
	adminKey        string
	client          *http.Client
	imageIngressURL string
}

// Every upstream path is selected by this adapter, never by browser input.
// Provider credentials remain in Sub2API and its account gateway performs I/O.
func (b *sub2Bridge) call(ctx context.Context, method, path, bearer string, body any, result any) error {
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, b.baseURL+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	} else {
		req.Header.Set("X-API-Key", b.adminKey)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("Sub2API request failed: %w", err)
	}
	defer resp.Body.Close()
	// The native executor bounds responses to 8 MiB; allow base64 envelope
	// overhead without accepting an unbounded gateway error or proxy response.
	encoded, err := io.ReadAll(io.LimitReader(resp.Body, (16<<20)+1))
	if err != nil {
		return err
	}
	if len(encoded) > 16<<20 {
		return fmt.Errorf("Sub2API response exceeded 16 MiB")
	}
	var envelope struct {
		Code    int             `json:"code"`
		Data    json.RawMessage `json:"data"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(encoded, &envelope) != nil {
		return fmt.Errorf("Sub2API returned HTTP %d without a valid JSON envelope", resp.StatusCode)
	}
	if resp.StatusCode >= 300 || envelope.Code != 0 {
		return &bridgeError{status: resp.StatusCode, message: envelope.Message}
	}
	if result != nil {
		return json.Unmarshal(envelope.Data, result)
	}
	return nil
}

type bridgeError struct {
	status  int
	message string
}

func (e *bridgeError) Error() string { return fmt.Sprintf("Sub2API HTTP %d: %s", e.status, e.message) }

func (b *sub2Bridge) verifyAdmin(ctx context.Context, token string) error {
	// Always consult the configured server: a claimed user_id or a locally
	// decoded JWT must never grant administrative access on its own.
	if token == "" {
		return &bridgeError{status: 401, message: "Please sign in to Sub2API"}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var user struct {
		Role string `json:"role"`
	}
	if err := b.call(ctx, http.MethodGet, "/api/v1/auth/me", token, nil, &user); err != nil {
		return err
	}
	if user.Role != "admin" {
		return &bridgeError{status: 403, message: "Administrator access is required"}
	}
	return nil
}

// imageIngressCall only targets the loopback relay. The browser never receives
// this URL or any process-level configuration.
func (b *sub2Bridge) imageIngressCall(ctx context.Context, method, path string, body any, result any) error {
	if b.imageIngressURL == "" {
		return fmt.Errorf("image ingress management endpoint is not configured")
	}
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, b.imageIngressURL+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("image ingress request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil {
		return err
	}
	if len(raw) > 4<<20 {
		return fmt.Errorf("image ingress response exceeded 4 MiB")
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("image ingress HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if result != nil && len(raw) != 0 {
		return json.Unmarshal(raw, result)
	}
	return nil
}

func (b *sub2Bridge) accounts() ([]candy.NativeCredential, error) {
	// Background test workers outlive their launching HTTP request, so inventory
	// reads have their own bounded context and use the server-only capability.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var accounts []candy.NativeCredential
	err := b.call(ctx, http.MethodGet, "/api/v1/admin/intelligence/accounts", "", nil, &accounts)
	return accounts, err
}

// Audio format selection is test code, so it lives outside Sub2API. This keeps
// its generic account executor independent of fixtures and provider probes.
func adaptAudio(body []byte, codex bool) ([]byte, error) {
	if !codex {
		return body, nil
	}
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	input, _ := request["input"].([]any)
	for _, value := range input {
		item, _ := value.(map[string]any)
		content, _ := item["content"].([]any)
		for i, value := range content {
			part, _ := value.(map[string]any)
			audio, ok := part["input_audio"].(map[string]any)
			if part["type"] != "input_audio" || !ok {
				continue
			}
			data, _ := audio["data"].(string)
			mime := "audio/wav"
			if audio["format"] == "mp3" {
				mime = "audio/mpeg"
			}
			content[i] = map[string]any{"type": "input_audio", "audio_url": "data:" + mime + ";base64," + data}
		}
	}
	return json.Marshal(request)
}

func (b *sub2Bridge) execute(ctx context.Context, id, model string, body []byte, headers http.Header) (candy.NativeResponse, error) {
	// Refresh metadata before constructing media so account type changes take
	// effect immediately; account availability is still enforced by Sub2API.
	accounts, err := b.accounts()
	if err != nil {
		return candy.NativeResponse{}, err
	}
	found := false
	for _, account := range accounts {
		if account.ID != id {
			continue
		}
		found = true
		body, err = adaptAudio(body, account.CodexProtocol)
		break
	}
	if err != nil {
		return candy.NativeResponse{}, err
	}
	if !found {
		return candy.NativeResponse{StatusCode: 404}, fmt.Errorf("account not found")
	}
	var result struct {
		StatusCode int    `json:"status_code"`
		Body       []byte `json:"body"`
		Error      string `json:"error"`
	}
	err = b.call(ctx, http.MethodPost, "/api/v1/admin/intelligence/execute", "", map[string]any{
		"account_id": id, "body": json.RawMessage(body), "headers": headers,
	}, &result)
	if err == nil && result.Error != "" {
		// A successful management envelope is not a successful model response.
		err = fmt.Errorf("%s", result.Error)
	}
	return candy.NativeResponse{StatusCode: result.StatusCode, Body: result.Body}, err
}

// Keep the test application's existing API vocabulary at its own boundary.
// Sub2API exposes only inventory, model discovery and pinned forwarding APIs.
func (b *sub2Bridge) dispatch(ctx context.Context, method, path string, body json.RawMessage) (int, []byte) {
	u, err := url.ParseRequestURI(path)
	if err != nil || u.IsAbs() || u.Host != "" {
		return apiError(400, "Invalid request path")
	}
	if strings.HasPrefix(u.Path, "/v0/management/plugins/cpa-codex-candy-eval/") {
		return candy.DispatchNative(method, u.Path, u.Query(), body)
	}
	var result any
	switch {
	case method == http.MethodGet && u.Path == "/v0/management/config":
		result = map[string]any{"api-keys": []string{}, "native": true}
	case method == http.MethodGet && u.Path == "/v8/management/config/api-keys":
		result = map[string]any{"groups": []any{}}
	case method == http.MethodGet && (u.Path == "/v1/models" || u.Path == "/v0/management/auth-files/models"):
		var models json.RawMessage
		err = b.call(ctx, http.MethodGet, "/api/v1/admin/intelligence/models?account_id="+url.QueryEscape(u.Query().Get("name")), "", nil, &models)
		result = models
	case method == http.MethodPatch && u.Path == "/v0/management/auth-files/status":
		// Scheduling goes through the existing account endpoint, which also
		// invalidates scheduler caches; never edit a database row directly.
		var change struct {
			Name     string `json:"name"`
			Disabled bool   `json:"disabled"`
		}
		if json.Unmarshal(body, &change) != nil {
			return apiError(400, "Invalid account update")
		}
		id, parseErr := strconv.ParseInt(change.Name, 10, 64)
		if parseErr != nil || id <= 0 {
			return apiError(400, "Invalid account ID")
		}
		err = b.call(ctx, http.MethodPost, "/api/v1/admin/accounts/"+strconv.FormatInt(id, 10)+"/schedulable", "", map[string]bool{"schedulable": !change.Disabled}, nil)
		result = map[string]string{"status": "ok"}
	default:
		return apiError(404, "Unsupported operation")
	}
	if err != nil {
		return apiError(502, err.Error())
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return apiError(500, err.Error())
	}
	return 200, encoded
}

func apiError(status int, message string) (int, []byte) {
	data, _ := json.Marshal(map[string]any{"error": map[string]string{"message": message}})
	return status, data
}
