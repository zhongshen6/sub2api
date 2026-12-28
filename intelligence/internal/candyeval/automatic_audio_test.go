package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestAutomaticAudioOnlyDefiniteCapabilityFailures(t *testing.T) {
	setupTest(t)
	previous := nativeExecutor
	t.Cleanup(func() { nativeExecutor = previous })
	modelDispatch = executeNativeModel
	for _, test := range []struct {
		name     string
		status   int
		answer   string
		err      error
		definite bool
	}{
		{"pass", 200, "lantern forty-two", nil, false},
		{"wrong", 200, "I cannot hear audio", nil, true},
		{"unsupported", 400, "", fmt.Errorf("audio is not supported by this model"), true},
		{"malformed", 400, "", fmt.Errorf("invalid base64 audio payload"), false},
		{"rate_limit", 429, "", fmt.Errorf("unsupported audio temporarily unavailable"), false},
		{"server", 503, "", fmt.Errorf("audio is not supported"), false},
		{"empty", 200, "", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			nativeExecutor = func(context.Context, string, string, []byte, http.Header) (NativeResponse, error) {
				return NativeResponse{StatusCode: test.status, Body: mockModelResponse(test.answer)}, test.err
			}
			result, err := RunAutomaticAudio(context.Background(), NativeCredential{ID: "17", Provider: "codex"}, "gpt-6.3-astra")
			if err != nil || result.DefiniteFailure != test.definite {
				t.Fatalf("unexpected verdict: %+v %v", result, err)
			}
			last := records.Audios["17"][len(records.Audios["17"])-1]
			if !last.Automatic || last.ID != result.RecordID || running["17"] != nil {
				t.Fatal("automatic history or busy lock lost")
			}
		})
	}
	mu.Lock()
	running["17"] = &progress{Test: "candy"}
	mu.Unlock()
	if _, err := RunAutomaticAudio(context.Background(), NativeCredential{ID: "17"}, "m"); err == nil {
		t.Fatal("manual test was not excluded")
	}
	delete(running, "17")
}

func TestAllNativeChecksUseShortInstructions(t *testing.T) {
	setupTest(t)
	modelDispatch = func(_ context.Context, _ credential, _ string, body any, _ http.Header) (modelResponse, error) {
		data, _ := json.Marshal(body)
		var request map[string]any
		_ = json.Unmarshal(data, &request)
		if request["instructions"] != defaultTestInstructions {
			t.Fatalf("missing shared instructions: %s", data)
		}
		if request["input"] != "original" {
			t.Fatal("prompt modified")
		}
		return modelResponse{}, nil
	}
	if _, err := executeModel(context.Background(), credential{}, "m", map[string]any{"input": "original"}, nil); err != nil {
		t.Fatal(err)
	}
	request, _ := codexTurn("17", "m", "", defaultTestInstructions, "q")
	if request.Instructions != defaultTestInstructions {
		t.Fatal("duplicate shared prefix")
	}
}
