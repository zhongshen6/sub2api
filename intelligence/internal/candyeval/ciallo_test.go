package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestCialloFace(t *testing.T) {
	for text, want := range map[string]bool{
		"Ciallo～(∠・ω< )⌒★ 你好":        true,
		"Ciallo~ ( ∠ ・ ω < ) ⌒ ☆ hi": true,
		"〜（∠・ω<）⌒★":                  false,
		"∼\n(∠・ω<)⌒☆":                true,
		"〰\u3000(∠・ω<\u00a0)⌒★":      true,
		"ciallo":                     false, "你好★": false, "～(∠・ω< )★": false,
		"～(∠・ω< )⌒": false,
	} {
		if got := cialloFace.MatchString(text); got != want {
			t.Errorf("Ciallo match %q = %v, want %v", text, got, want)
		}
	}
}

func TestEvaluateCiallo(t *testing.T) {
	setupTest(t)
	// Keep full long replies and ensure Ciallo is the only user prompt of this test.
	answer := "Ciallo～(∠・ω< )⌒☆ " + strings.Repeat("你好", 3000)
	hostCall = streamHost(func(_ string, payload any) (json.RawMessage, error) {
		_, prompt := sentTurn(payload)
		if prompt != "ciallo" {
			t.Fatalf("unexpected prompt: %q", prompt)
		}
		return mockModelResponse(answer), nil
	})
	r := evaluateCiallo(context.Background(), credential{ID: "a", Provider: "codex"}, "m", "low")
	if r.Status != "correct" || r.Answer != answer || r.Attempts != 1 || r.InputTokens != 12 || r.OutputTokens != 3 || r.DurationMS < 0 {
		t.Fatalf("unexpected result: %+v", r)
	}
	hostCall = streamHost(func(string, any) (json.RawMessage, error) { return mockModelResponse("hello"), nil })
	if r := evaluateCiallo(context.Background(), credential{ID: "a", Provider: "codex"}, "m", "low"); r.Status != "wrong" || r.Error != "" || r.Attempts != 1 {
		t.Fatalf("a miss is not a transport error: %+v", r)
	}
	hostCall = func(string, any) (json.RawMessage, error) {
		return nil, &EnvelopeError{Code: "invalid", Message: "bad model", HTTPStatus: 400}
	}
	if r := evaluateCiallo(context.Background(), credential{ID: "a", Provider: "codex"}, "m", "low"); r.Status != "failed" || r.Error == "" || r.Attempts != 1 {
		t.Fatalf("a request error must not become a miss: %+v", r)
	}
}

func TestCialloScopeAndHistoryIsolation(t *testing.T) {
	setupTest(t)
	records.Candies.add("a", candyRecord{record: record{ID: "candy", Status: "correct"}})
	records.Fingerprints.add("a", fingerprintRecord{record: record{ID: "fp", Status: "completed"}})
	records.Pelicans.add("a", pelicanRecord{record: record{ID: "pelican", Status: "completed"}})
	hostCall = streamHost(func(method string, payload any) (json.RawMessage, error) {
		if method == "host.auth.list" {
			return json.RawMessage(`{"files":[{"id":"a","provider":"codex"},{"id":"b","provider":"codex"},{"id":"off","provider":"codex","disabled":true}]}`), nil
		}
		if method != "host.model.execute_stream" {
			return nil, fmt.Errorf("unexpected %s", method)
		}
		return mockModelResponse("～(∠・ω< )⌒★"), nil
	})
	// A single target never runs on its neighbor; a batch skips unsupported and disabled accounts.
	if r := cialloRunResponse([]byte(`{"credential_ids":["a"],"model":"m","runs":1}`)); r.StatusCode != http.StatusOK {
		t.Fatal(string(r.Body))
	}
	tasks.Wait()
	if len(records.Ciallos["a"]) != 1 || len(records.Ciallos["b"]) != 0 {
		t.Fatal("single-credential selection leaked")
	}
	if r := cialloRunResponse([]byte(`{"all":true,"model":"m","runs":2,"model_catalog":{"b":[]}}`)); string(r.Body) != `{"started":1,"skipped":1,"unchecked":1}` {
		t.Fatal(string(r.Body))
	}
	tasks.Wait()
	if len(records.Ciallos["a"]) != 3 || len(records.Ciallos["b"]) != 1 || records.Ciallos["b"][0].Status != "skipped" || len(records.Ciallos["off"]) != 0 {
		t.Fatal("incorrect batch scope")
	}
	records, loaded = emptyState(), false
	loadState()
	if len(records.Ciallos["a"]) != 3 || len(records.Candies["a"]) != 1 || len(records.Fingerprints["a"]) != 1 || len(records.Pelicans["a"]) != 1 {
		t.Fatal("test histories were lost during reload")
	}
	if r := clearRecordsResponse("ciallo"); r.StatusCode != http.StatusOK || len(records.Ciallos) != 0 || len(records.Candies["a"]) != 1 {
		t.Fatal("clearing Ciallo changed candy history")
	}
}

func TestCialloAdditiveSchemaTwo(t *testing.T) {
	// Original v0.4.4 state keeps its schema, IDs, metrics and full old test payloads.
	s, version, err := readState([]byte(`{"schema_version":2,"candies":{"a":[{"id":"old","status":"correct","answer":"21","input_tokens":123}]},"fingerprints":{},"pelicans":{}}`))
	if err != nil || version != 2 || s.Ciallos == nil || s.Candies["a"][0].ID != "old" || s.Candies["a"][0].InputTokens != 123 {
		t.Fatalf("additive schema load failed: %+v, %v", s, err)
	}
}
