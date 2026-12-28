package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Reuse a recorded model answer from the official conformance suite for mocks.
var fingerprintAnswer = func() string {
	raw, err := os.ReadFile("testdata/lm-detector-golden.json")
	if err != nil {
		panic(err)
	}
	return mustDecode[struct {
		Cases []struct{ Outputs []fingerprintOutput }
	}](raw).Cases[0].Outputs[0].Text
}()

func TestFingerprintUpstreamParity(t *testing.T) {
	// Compare the entire canonical SDK result, including diagnostics, decision,
	// calibration, rankings and probabilities against its official fixtures.
	raw, err := os.ReadFile("testdata/lm-detector-golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var suite struct {
		Cases []struct {
			Name     string
			Strict   bool
			Outputs  []fingerprintOutput
			Expected fingerprintAttribution
		}
	}
	if err = json.Unmarshal(raw, &suite); err != nil {
		t.Fatal(err)
	}
	for _, tt := range suite.Cases {
		if tt.Strict {
			continue
		}
		got, err := analyzeFingerprint(tt.Outputs)
		if err != nil {
			t.Fatal(err)
		}
		want := tt.Expected
		assertFingerprintJSON(t, tt.Name, want, got)
	}
}

func TestFingerprintParseAndChallenges(t *testing.T) {
	for text, want := range map[string][]int{
		"生成 300 个：1, 22, 355, 0, 356, 99。完成 4": {1, 22, 355, 99},
		"1,2 words 3,4": {1, 2},
		"1,2 中文 3,4,5":  {3, 4, 5},
		"1,2 😀 3,4":     {1, 2, 3, 4},
	} {
		if got := parseNumbers(text); !reflect.DeepEqual(got, want) {
			t.Fatalf("parse %q = %v, want %v", text, got, want)
		}
	}
	if got, err := analyzeFingerprint([]fingerprintOutput{{Text: strings.Repeat("42,", 164), ExpectedCount: 300}}); err != nil || got.UsedOutputs != 0 {
		t.Fatal("short output was accepted")
	}
	if got, err := analyzeFingerprint([]fingerprintOutput{{Text: strings.Repeat("42,", 165), ExpectedCount: 300}}); err != nil || got.UsedOutputs != 1 || got.Decision != "not_model" || len(got.Results) != 0 {
		t.Fatalf("repeated numbers = %+v, %v", got, err)
	}
	seen := map[int]bool{}
	for _, c := range fingerprintChallenges() {
		if seen[c.ExpectedCount] || c.ExpectedCount < 292 || c.ExpectedCount > 332 || c.Instructions != "" || c.Prompt == "" {
			t.Fatalf("bad challenge: %+v", c)
		}
		seen[c.ExpectedCount] = true
	}
	if fingerprintModelID("openai/GPT-6.1-sol") != "gpt-6-astra" || fingerprintModelID("deepseek/deepseek-flash") != "deepseek-v4.1-flash-1214" || fingerprintModelID("gpt-6-sol") != "gpt-6-sol" {
		t.Fatal("aliased models must compare as their candidates")
	}
}

func fingerprintTestHost(t *testing.T, answer func() (string, int)) {
	t.Helper()
	hostCall = streamHost(func(method string, payload any) (json.RawMessage, error) {
		if method == "host.auth.list" {
			return json.RawMessage(`{"files":[{"id":"a","name":"a","provider":"codex"},{"id":"off","name":"off","provider":"codex","disabled":true}]}`), nil
		}
		if method != "host.model.execute_stream" {
			return nil, fmt.Errorf("unexpected %s", method)
		}
		body, prompt := sentTurn(payload)
		if body["reasoning"] != nil || body["instructions"] != defaultTestInstructions || body["tools"] != nil || len(body["input"].([]any)) != 1 || !strings.Contains(prompt, "355") {
			t.Error("unexpected challenge parameters")
		}
		if len(body) != 5 || body["model"] != "test-model" || body["stream"] != true || body["store"] != false {
			t.Error("request differs from Dubias plus the shared short instruction")
		}
		text, status := answer()
		if status != http.StatusOK {
			return nil, &EnvelopeError{Code: "upstream", Message: text, HTTPStatus: status}
		}
		return mockModelResponse(text), nil
	})
}

func TestFingerprintRunAndPersistence(t *testing.T) {
	setupTest(t)
	var calls atomic.Int32
	// One failed challenge must stay failed, with two valid replies scored.
	fingerprintTestHost(t, func() (string, int) {
		if calls.Add(1) == 1 {
			return "无法回答", 200
		}
		return fingerprintAnswer, 200
	})
	records.Candies.add("a", candyRecord{record: record{Model: "preserved"}})
	records.Pelicans.add("a", pelicanRecord{record: record{Model: "preserved"}})
	response := fingerprintRunResponse([]byte(`{"all":true,"model":"test-model","concurrency":1}`))
	if response.StatusCode != 200 {
		t.Fatalf("run: %s", response.Body)
	}
	tasks.Wait()
	r := records.Fingerprints["a"][0]
	if calls.Load() != 3 || r.Status != "partial" || r.Attribution.Decision != "partial" || r.Attribution.Prediction == "" || r.Attribution.UsedOutputs != 2 || len(r.Samples) != 3 ||
		r.Samples[0].Attempts != 1 || r.Samples[0].Error != "有效数字不足" || r.Samples[0].Text != "无法回答" ||
		r.Concurrency != 1 || r.InputTokens != 36 || r.OutputTokens != 9 || r.ReasoningTokens != 3 {
		t.Fatalf("result=%+v calls=%d", r, calls.Load())
	}
	if len(records.Fingerprints["off"]) != 0 {
		t.Fatal("disabled credential ran")
	}
	records, loaded = emptyState(), false
	loadState()
	if len(records.Fingerprints["a"]) != 1 || records.Fingerprints["a"][0].Attribution.Prediction != r.Attribution.Prediction || records.Fingerprints["a"][0].ReasoningTokens != 3 || records.Fingerprints["a"][0].InputTokens != 36 || records.Fingerprints["a"][0].OutputTokens != 9 {
		t.Fatal("history did not survive reload")
	}
	if summary := r.summary(); summary.Samples != nil || summary.Attribution.Results != nil || summary.Attribution.Prediction != r.Attribution.Prediction || len(r.Samples) != 3 {
		t.Fatal("summaries must drop details without touching stored records")
	}
	detail := handleManagement(managementRequest{Method: http.MethodGet, Path: managementBase + "/fingerprint/record", Query: url.Values{"credential_id": {"a"}, "id": {r.ID}}})
	if detail.StatusCode != 200 || !bytes.Contains(detail.Body, []byte(`"samples":[`)) {
		t.Fatalf("record = %s", detail.Body)
	}
	if recordResponse("fingerprint", url.Values{"credential_id": {"a"}, "id": {"missing"}}).StatusCode != http.StatusNotFound {
		t.Fatal("missing record was found")
	}
	if clearRecordsResponse("candy").StatusCode != 200 || len(records.Fingerprints["a"]) != 1 {
		t.Fatal("candy clear removed fingerprint records")
	}
	if clearRecordsResponse("fingerprint").StatusCode != 200 || len(records.Fingerprints) != 0 || len(records.Pelicans["a"]) != 1 {
		t.Fatal("fingerprint clear affected other records")
	}
}

// Both refused answers and HTTP errors consume exactly one request per sample.
func TestFingerprintLimitsAndHardFailure(t *testing.T) {
	for _, tc := range []struct {
		status int
		reason string
		calls  int32
	}{{200, "有效数字不足", fingerprintTarget}, {401, "拒答", fingerprintTarget}} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			setupTest(t)
			var calls atomic.Int32
			fingerprintTestHost(t, func() (string, int) { calls.Add(1); return "拒答", tc.status })
			fingerprintRunResponse([]byte(`{"all":true,"model":"test-model"}`))
			tasks.Wait()
			if r := records.Fingerprints["a"][0]; calls.Load() != tc.calls || r.Status != "failed" || !strings.Contains(r.Error, tc.reason) {
				t.Fatalf("calls=%d result=%+v", calls.Load(), r)
			}
		})
	}
}

func TestFingerprintCancellationAndBusy(t *testing.T) {
	setupTest(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	fingerprintTestHost(t, func() (string, int) { calls.Add(1); close(entered); <-release; return strings.Repeat("42,", 320), 200 })
	fingerprintRunResponse([]byte(`{"all":true,"model":"test-model","concurrency":1}`))
	<-entered
	for _, run := range []func([]byte) managementResponse{fingerprintRunResponse, candyRunResponse} {
		r := run([]byte(`{"all":true,"model":"test-model"}`))
		var summary runSummary
		_ = json.Unmarshal(r.Body, &summary)
		if summary.Busy != 1 {
			close(release)
			t.Fatalf("busy check failed: %s", r.Body)
		}
	}
	cancelResponse([]byte(`{"credential_ids":["a"]}`))
	close(release)
	tasks.Wait()
	if calls.Load() != 1 || records.Fingerprints["a"][0].Status != "cancelled" || len(running) != 0 || records.Fingerprints["a"][0].InputTokens != 12 || records.Fingerprints["a"][0].OutputTokens != 3 || records.Fingerprints["a"][0].ReasoningTokens != 1 {
		t.Fatal("cancellation failed")
	}
}

func TestFingerprintStopDuringLastRequest(t *testing.T) {
	for _, tc := range []struct {
		name, answer, want string
		status             int
		answered           int64
	}{
		{"completed", strings.Repeat("42,", 320), "cancelled", 200, 3},
		{"invalid_answer", "拒答", "cancelled", 200, 3},
		{"terminal_error", "", "cancelled", 401, 2},
		{"interrupted_retry", "", "cancelled", 503, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupTest(t)
			var calls atomic.Int32
			fingerprintTestHost(t, func() (string, int) {
				if calls.Add(1) == fingerprintTarget {
					cancelResponse([]byte(`{"credential_ids":["a"]}`))
					return tc.answer, tc.status
				}
				return strings.Repeat("42,", 320), 200
			})
			fingerprintRunResponse([]byte(`{"all":true,"model":"test-model","concurrency":1}`))
			tasks.Wait()
			r := records.Fingerprints["a"][0]
			if calls.Load() != fingerprintTarget || r.Status != tc.want || len(r.Samples) != fingerprintTarget || r.InputTokens != tc.answered*12 || r.OutputTokens != tc.answered*3 || r.ReasoningTokens != tc.answered {
				t.Fatalf("calls=%d result=%+v", calls.Load(), r)
			}
		})
	}
}

func TestFingerprintValidation(t *testing.T) {
	setupTest(t)
	for _, body := range []string{`{`, `{"model":""}`, `{"model":"m(high)"}`, `{"model":"m","concurrency":4}`, `{"model":"m","concurrency":-1}`} {
		if r := fingerprintRunResponse([]byte(body)); r.StatusCode != http.StatusBadRequest {
			t.Fatalf("accepted %s", body)
		}
	}
	fingerprintTestHost(t, func() (string, int) { t.Error("unsupported model requested"); return "", 500 })
	fingerprintRunResponse([]byte(`{"all":true,"model":"test-model","model_catalog":{"a":[]}}`))
	if records.Fingerprints["a"][0].Status != "skipped" {
		t.Fatal("unsupported model not skipped")
	}
}

func TestFingerprintConcurrency(t *testing.T) {
	for _, concurrency := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(concurrency), func(t *testing.T) {
			setupTest(t)
			want := concurrency
			if want == 0 {
				want = fingerprintTarget
			}
			started, release := make(chan struct{}, 3), make(chan struct{})
			var active, peak atomic.Int32
			fingerprintTestHost(t, func() (string, int) {
				n := active.Add(1)
				defer active.Add(-1)
				for old := peak.Load(); n > old; old = peak.Load() {
					if peak.CompareAndSwap(old, n) {
						break
					}
				}
				started <- struct{}{}
				<-release
				return strings.Repeat("42,", 320), 200
			})
			fingerprintRunResponse([]byte(fmt.Sprintf(`{"all":true,"model":"test-model","concurrency":%d}`, concurrency)))
			for i := 0; i < want; i++ {
				select {
				case <-started:
				case <-time.After(time.Second):
					close(release)
					tasks.Wait()
					t.Fatal("configured challenges did not start concurrently")
				}
			}
			select {
			case <-started:
				close(release)
				tasks.Wait()
				t.Fatal("per-credential concurrency exceeded")
			case <-time.After(20 * time.Millisecond):
			}
			close(release)
			tasks.Wait()
			r := records.Fingerprints["a"][0]
			if peak.Load() != int32(want) || r.Concurrency != want || r.Status != "completed" || len(r.Samples) != 3 {
				t.Fatalf("peak=%d result=%+v", peak.Load(), r)
			}
		})
	}
}
