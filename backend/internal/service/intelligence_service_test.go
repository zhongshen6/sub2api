//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type intelligenceAccountRepo struct {
	AccountRepository
	account *Account
}

func (r *intelligenceAccountRepo) GetByID(context.Context, int64) (*Account, error) {
	return r.account, nil
}

func TestNativeIntelligenceUsesAccountGateway(t *testing.T) {
	account := instructionsEchoOAuthAccount(false)
	proxyID := int64(7)
	account.ProxyID = &proxyID
	account.Proxy = &Proxy{Protocol: "socks5", Host: "127.0.0.1", Port: 1080}
	upstream := instructionsEchoUpstream(`"native"`)
	svc := &AccountTestService{
		accountRepo:          &intelligenceAccountRepo{account: account},
		openaiGatewayService: &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream},
	}
	// Assert provider-bound authentication, routing and prompt instead of only
	// mocking the adapter callback. The normal gateway owns every one of them.
	result, err := svc.executeIntelligenceRequest(context.Background(), "501", "gpt-6.1-sol",
		[]byte(`{"model":"gpt-6.1-sol","input":[{"role":"user","content":"ciallo"}],"stream":true,"store":false}`),
		http.Header{"User-Agent": {"native-candy-test"}})
	require.NoError(t, err)
	require.Equal(t, 200, result.StatusCode)
	require.Contains(t, string(result.Body), "response.completed")
	require.Equal(t, "socks5://127.0.0.1:1080", upstream.lastProxyURL)
	require.Equal(t, "Bearer oauth-token", upstream.lastReq.Header.Get("Authorization"))
	require.Contains(t, gjson.GetBytes(upstream.lastBody, "input").Raw, "ciallo")
	require.Equal(t, "", gjson.GetBytes(upstream.lastBody, "instructions").String())
	require.Equal(t, int64(1), gjson.GetBytes(upstream.lastBody, "input.#").Int())
	require.Equal(t, "https://chatgpt.com/backend-api/codex/responses", upstream.lastReq.URL.String())
}

func TestNativeIntelligenceKeepsAudioAndOmitsDefaultContext(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		name := "normal"
		if passthrough {
			name = "passthrough"
		}
		t.Run(name, func(t *testing.T) {
			account := instructionsEchoOAuthAccount(passthrough)
			upstream := instructionsEchoUpstream(`"native"`)
			cfg := &config.Config{}
			cfg.Gateway.ForceCodexCLI = true
			svc := &AccountTestService{
				accountRepo:          &intelligenceAccountRepo{account: account},
				openaiGatewayService: &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream},
			}
			// Even a forced Codex client must keep a diagnostic request clean.
			body := []byte(`{"model":"gpt-6.3-astra","instructions":"","input":[{"role":"user","content":[{"type":"input_text","text":"transcribe"},{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}}]}],"stream":true,"store":false}`)
			result, err := svc.executeIntelligenceRequest(context.Background(), "501", "gpt-6.3-astra", body, http.Header{})
			require.NoError(t, err)
			require.Equal(t, 200, result.StatusCode)
			require.Equal(t, "", gjson.GetBytes(upstream.lastBody, "instructions").String())
			require.Equal(t, int64(1), gjson.GetBytes(upstream.lastBody, "input.#").Int())
			require.Equal(t, "data:audio/wav;base64,UklGRg==", gjson.GetBytes(upstream.lastBody, "input.0.content.1.audio_url").String())
			require.False(t, gjson.GetBytes(upstream.lastBody, "tools").Exists())
		})
	}
}

func TestNativeIntelligenceRejectsDisabledAccount(t *testing.T) {
	account := instructionsEchoOAuthAccount(false)
	account.Schedulable = false
	svc := &AccountTestService{accountRepo: &intelligenceAccountRepo{account: account}}
	result, err := svc.executeIntelligenceRequest(context.Background(), "501", "gpt-6.1-sol", nil, nil)
	require.Error(t, err)
	require.Equal(t, 400, result.StatusCode)
}

func TestNativeIntelligencePublicAPIKeepsStandardAudio(t *testing.T) {
	// OAuth-only adaptation must never change public Responses audio blocks.
	account := instructionsEchoOAuthAccount(true)
	account.Type = AccountTypeAPIKey
	account.Credentials = map[string]any{"api_key": "synthetic-key", "base_url": "https://example.com"}
	upstream := instructionsEchoUpstream(`"native"`)
	svc := &AccountTestService{
		accountRepo:          &intelligenceAccountRepo{account: account},
		openaiGatewayService: &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream},
	}
	body := []byte(`{"model":"gpt-6.3-astra","instructions":"","input":[{"role":"user","content":[{"type":"input_text","text":"transcribe"},{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}}]}],"stream":true,"store":false}`)
	_, err := svc.executeIntelligenceRequest(context.Background(), "501", "gpt-6.3-astra", body, http.Header{})
	require.NoError(t, err)
	require.Equal(t, "UklGRg==", gjson.GetBytes(upstream.lastBody, "input.0.content.1.input_audio.data").String())
	require.False(t, gjson.GetBytes(upstream.lastBody, "input.0.content.1.audio_url").Exists())
}
