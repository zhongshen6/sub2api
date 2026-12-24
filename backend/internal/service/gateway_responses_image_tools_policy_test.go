//go:build unit

package service

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAnthropicResponsesImageToolPolicy(t *testing.T) {
	// Strip declarations only: input images and unrelated client tools must survive.
	body := []byte(`{"model":"claude-sonnet-4.5","tools":[
		{"type":"tool_search","execution":"client"},
		{"type":"function","name":"read_file","parameters":{"type":"object"}},
		{"type":"image_generation"},
		{"type":"namespace","name":"image_gen","tools":[{"type":"function","name":"imagegen"}]}
	],"input":[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"inspect"},{"type":"input_image","image_url":"data:image/png;base64,aW1hZ2U="}]},
		{"type":"additional_tools","tools":[{"type":"image_generation"}]}
	],"tool_choice":{"type":"image_generation"}}`)
	for _, test := range []struct{ name, platform, protocol string }{
		{"anthropic", PlatformAnthropic, ""},
		{"multi-protocol-anthropic", PlatformDeepseek, APIProtocolAnthropic},
		{"adaptive", PlatformDeepseek, APIProtocolAdaptive},
	} {
		t.Run(test.name, func(t *testing.T) {
			account := &Account{Platform: test.platform, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"api_protocol": test.protocol},
				Extra:       map[string]any{featureKeyCodexImageGenerationExplicitToolPolicy: "strip"}}
			adapted, mapping, err := adaptResponsesClientToolsForAnthropic(body, account)
			require.NoError(t, err)
			require.True(t, mapping.ToolSearch)
			require.Equal(t, int64(2), gjson.GetBytes(adapted, "tools.#").Int())
			require.False(t, gjson.GetBytes(adapted, "tool_choice").Exists())
			require.Equal(t, int64(1), gjson.GetBytes(adapted, "input.#").Int())
			require.Equal(t, "data:image/png;base64,aW1hZ2U=", gjson.GetBytes(adapted, "input.0.content.1.image_url").String())
			require.NotContains(t, string(adapted), "image_generation")
			require.NotContains(t, string(adapted), "image_gen")

			var responses apicompat.ResponsesRequest
			require.NoError(t, json.Unmarshal(adapted, &responses))
			anthropic, err := apicompat.ResponsesToAnthropicRequest(&responses)
			require.NoError(t, err)
			for _, tool := range anthropic.Tools {
				require.NotEmpty(t, tool.Name)
			}
		})
	}
}

func TestAnthropicResponsesImageToolPolicyKeepsDefaultBehavior(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4.5","input":"hello","tools":[{"type":"image_generation"}]}`)
	for _, account := range []*Account{
		nil,
		{Platform: PlatformAnthropic},
		{Platform: PlatformAnthropic, Extra: map[string]any{featureKeyCodexImageGenerationExplicitToolPolicy: "allow"}},
	} {
		adapted, _, err := adaptResponsesClientToolsForAnthropic(body, account)
		require.NoError(t, err)
		require.JSONEq(t, string(body), string(adapted))
	}
}

func TestAnthropicResponsesImageToolPolicyNestedOverride(t *testing.T) {
	account := &Account{Platform: PlatformAnthropic, Extra: map[string]any{
		PlatformAnthropic: map[string]any{featureKeyCodexImageGenerationExplicitToolPolicy: "strip"},
	}}
	require.Equal(t, "strip", account.CodexImageGenerationExplicitToolPolicy())
	// A top-level allow overrides a previously saved nested strip policy.
	account.Extra[featureKeyCodexImageGenerationExplicitToolPolicy] = "allow"
	require.Equal(t, "allow", account.CodexImageGenerationExplicitToolPolicy())
}
