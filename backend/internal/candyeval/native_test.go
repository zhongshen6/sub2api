package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestNativeTransportPreservesFourChecks(t *testing.T) {
	setupTest(t)
	previous := nativeExecutor
	t.Cleanup(func() { nativeExecutor = previous })
	modelDispatch = executeNativeModel
	// Every original probe must use the same native request boundary. In
	// particular fingerprint prompts and pelican instructions remain unchanged.
	for _, prompt := range []string{candyPrompt, cialloPrompt, "Return 320 numbers", "Draw a pelican riding a bicycle"} {
		t.Run(prompt[:min(len(prompt), 12)], func(t *testing.T) {
			nativeExecutor = func(ctx context.Context, id, model string, body []byte, headers http.Header) (NativeResponse, error) {
				encodedPrompt, _ := json.Marshal(prompt)
				if id != "17" || model != "gpt-6.1-sol" || ctx.Err() != nil || !strings.Contains(string(body), string(encodedPrompt)) {
					t.Fatalf("native request lost account, model or prompt: %s", body)
				}
				response := mockModelResponse("21")
				return NativeResponse{StatusCode: 200, Body: []byte(`data: {"type":"response.completed","response":` + string(response) + "}\n\n")}, nil
			}
			body, headers := codexTurn("17", "gpt-6.1-sol", "low", "", prompt)
			result, err := executeModel(context.Background(), credential{ID: "17", Provider: "codex"}, "gpt-6.1-sol", body, headers)
			if err != nil || result.Answer != "21" || result.InputTokens != 12 {
				t.Fatalf("native result: %+v %v", result, err)
			}
		})
	}
}

func TestNativeOriginalUIIncludesAudioTab(t *testing.T) {
	page := string(NativeUI())
	for _, test := range []string{"candy", "ciallo", "fingerprint", "pelican", "audio"} {
		if !strings.Contains(page, `id="tab-`+test+`"`) || !strings.Contains(page, `id="`+test+`-panel"`) {
			t.Fatalf("missing original UI for %s", test)
		}
	}
	if !json.Valid(mockModelResponse("ok")) || !strings.Contains(page, "window.parent.sub2CandyHost") {
		t.Fatal("native host boundary is missing")
	}
}
