//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Exercise actual forwarding on both Anthropic paths, not only the shared adapter.
// The client remains the search executor; its result supplies the next tool schema.
func TestResponsesAnthropicClientToolSearchRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, native := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			name := "anthropic"
			if native {
				name = "native-anthropic"
			}
			if stream {
				name += "-stream"
			} else {
				name += "-buffered"
			}
			t.Run(name, func(t *testing.T) {
				forward := func(body []byte, sse string) ([]byte, []byte) {
					recorder := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(recorder)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
					response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}
					account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-key", "base_url": "https://relay.example"}}
					account.Extra = map[string]any{featureKeyCodexImageGenerationExplicitToolPolicy: codexImageGenerationExplicitToolPolicyStrip}
					cfg := &config.Config{}
					var sent []byte
					if native {
						// This branch is selected for multi-protocol Anthropic endpoints.
						account.Platform = PlatformDeepseek
						account.Credentials["api_protocol"] = APIProtocolAnthropic
						upstream := &httpUpstreamRecorder{resp: response}
						svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
						_, err := svc.forwardResponsesViaNativeAnthropic(context.Background(), c, account, body, "")
						require.NoError(t, err)
						sent = upstream.lastBody
					} else {
						upstream := &anthropicHTTPUpstreamRecorder{resp: response}
						svc := &GatewayService{cfg: cfg, httpUpstream: upstream}
						_, err := svc.ForwardAsResponses(context.Background(), c, account, body, nil)
						require.NoError(t, err)
						sent = upstream.lastBody
					}
					require.Equal(t, 200, recorder.Code)
					return sent, recorder.Body.Bytes()
				}
				request := map[string]any{
					"model": "claude-sonnet-4.5", "stream": stream, "input": "Find a local tool",
					"tools": []any{
						map[string]any{"type": "tool_search", "execution": "client"},
						map[string]any{"type": "image_generation"},
					},
				}
				body, err := json.Marshal(request)
				require.NoError(t, err)
				searchStream := strings.NewReplacer("codex_app__read_thread", "tool_search", `{"thread_id":"123"}`, `{"query":"local docs"}`).Replace(namespaceToolAnthropicStream())
				sent, received := forward(body, searchStream)
				require.Equal(t, "tool_search", gjson.GetBytes(sent, "tools.0.name").String())
				require.Equal(t, int64(1), gjson.GetBytes(sent, "tools.#").Int())
				require.NotContains(t, string(sent), "image_generation")

				// Codex dispatches search from output_item.done, with object arguments.
				var call json.RawMessage
				if stream {
					for _, line := range strings.Split(string(received), "\n") {
						if !strings.HasPrefix(line, "data: ") {
							continue
						}
						data := strings.TrimPrefix(line, "data: ")
						if gjson.Get(data, "type").String() == "response.output_item.done" {
							call = json.RawMessage(gjson.Get(data, "item").Raw)
						}
					}
					require.NotContains(t, string(received), "response.function_call_arguments")
				} else {
					call = json.RawMessage(gjson.GetBytes(received, "output.0").Raw)
				}
				require.Equal(t, "tool_search_call", gjson.GetBytes(call, "type").String())
				require.Equal(t, "client", gjson.GetBytes(call, "execution").String())
				require.True(t, gjson.GetBytes(call, "arguments").IsObject())
				require.Equal(t, "local docs", gjson.GetBytes(call, "arguments.query").String())
				callID := gjson.GetBytes(call, "call_id").String()
				require.NotEmpty(t, callID)

				// Simulate the client's search result; the hidden tool was absent initially.
				request["input"] = []any{call, map[string]any{
					"type": "tool_search_output", "call_id": callID, "execution": "client", "status": "completed",
					"tools": []any{map[string]any{"type": "namespace", "name": "codex_app", "tools": []any{
						map[string]any{"type": "function", "name": "read_thread", "parameters": map[string]any{"type": "object", "properties": map[string]any{"thread_id": map[string]any{"type": "string"}}}},
					}}},
				}}
				body, err = json.Marshal(request)
				require.NoError(t, err)
				sent, received = forward(body, namespaceToolAnthropicStream())
				require.Contains(t, gjson.GetBytes(sent, "tools").Raw, "codex_app__read_thread")
				require.Contains(t, gjson.GetBytes(sent, "messages").Raw, `"type":"tool_result"`)
				require.Contains(t, string(received), `"namespace":"codex_app"`)
				require.Contains(t, string(received), `"name":"read_thread"`)
			})
		}
	}
}
