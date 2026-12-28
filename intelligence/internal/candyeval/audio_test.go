package plugin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAudioProbeUsesRealSpeechWithoutLeakingAnswer(t *testing.T) {
	setupTest(t)
	previous := nativeExecutor
	t.Cleanup(func() { nativeExecutor = previous })
	modelDispatch = executeNativeModel
	// Verify the serialized native request, not merely the local builder.
	nativeExecutor = func(_ context.Context, id, model string, body []byte, _ http.Header) (NativeResponse, error) {
		var request codexRequest
		if err := json.Unmarshal(body, &request); err != nil {
			t.Fatal(err)
		}
		if id != "17" || model != "gpt-6.3-astra" || len(request.Input) != 1 || request.Instructions != defaultTestInstructions || len(request.Input[0].Content) != 2 {
			t.Fatalf("incorrect audio test envelope: %s", body[:min(len(body), 300)])
		}
		prompt, media := request.Input[0].Content[0], request.Input[0].Content[1]
		// Answer text must not be obtainable by reading the textual question.
		if strings.Contains(strings.ToLower(prompt.Text), "lantern") || strings.Contains(prompt.Text, "42") || media.Type != "input_audio" || media.InputAudio.Format != "wav" {
			t.Fatal("audio missing or answer leaked into prompt")
		}
		wav, err := base64.StdEncoding.DecodeString(media.InputAudio.Data)
		if err != nil || len(wav) < 32000 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
			t.Fatal("invalid speech fixture")
		}
		return NativeResponse{StatusCode: 200, Body: mockModelResponse("The secret word is lantern. The number is forty-two.")}, nil
	}
	r := evaluateAudio(context.Background(), credential{ID: "17", Provider: "codex"}, "gpt-6.3-astra", "low")
	if r.Status != "correct" || r.Attempts != 1 || r.InputTokens != 12 {
		t.Fatalf("audio should pass: %+v", r)
	}
}

func TestAudioErrorsAndIncorrectContentNeverPass(t *testing.T) {
	setupTest(t)
	previous := nativeExecutor
	t.Cleanup(func() { nativeExecutor = previous })
	modelDispatch = executeNativeModel
	for _, tc := range []struct {
		// Successful HTTP transport alone does not prove audio understanding.
		name     string
		response NativeResponse
		err      error
		status   string
	}{
		{"400", NativeResponse{StatusCode: 400, Body: []byte(`{"error":"audio unsupported"}`)}, nil, "failed"},
		{"503", NativeResponse{StatusCode: 503}, fmt.Errorf("HTTP 503"), "failed"},
		{"sse_error", NativeResponse{StatusCode: 200, Body: []byte("data: {\"type\":\"error\",\"message\":\"unsupported audio\"}\n\n")}, nil, "failed"},
		{"failed_with_matching_text", NativeResponse{StatusCode: 200, Body: []byte(`{"status":"failed","output":[{"type":"message","content":[{"type":"output_text","text":"lantern 42"}]}]}`)}, nil, "failed"},
		{"empty", NativeResponse{StatusCode: 200, Body: mockModelResponse("")}, nil, "failed"},
		{"wrong", NativeResponse{StatusCode: 200, Body: mockModelResponse("I cannot hear this audio")}, nil, "wrong"},
		{"wrong_number", NativeResponse{StatusCode: 200, Body: mockModelResponse("lantern 43")}, nil, "wrong"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Every attempted failure remains pinned and is recorded exactly once.
			calls := 0
			nativeExecutor = func(context.Context, string, string, []byte, http.Header) (NativeResponse, error) {
				calls++
				return tc.response, tc.err
			}
			r := evaluateAudio(context.Background(), credential{ID: "17", Provider: "codex"}, "m", "none")
			if r.Status != tc.status || r.Attempts != 1 || calls != 1 {
				t.Fatalf("error was accepted or retried: %+v calls=%d", r, calls)
			}
		})
	}
}

func TestAudioStateIsAdditiveAndCanBeCleared(t *testing.T) {
	setupTest(t)
	// Adding an audio history must not migrate away pre-existing test records.
	s, version, err := readState([]byte(`{"schema_version":2,"candies":{"17":[{"id":"old","status":"correct"}]}}`))
	if err != nil || version != 2 || s.Audios == nil || s.Candies["17"][0].ID != "old" {
		t.Fatalf("old records not preserved: %+v %v", s, err)
	}
	records.Candies = s.Candies
	records.Audios.add("17", candyRecord{record: record{ID: "audio", Status: "correct"}})
	if r := clearRecordsResponse("audio"); r.StatusCode != 200 || len(records.Audios) != 0 || len(records.Candies["17"]) != 1 {
		t.Fatal("clearing audio changed another test")
	}
}
