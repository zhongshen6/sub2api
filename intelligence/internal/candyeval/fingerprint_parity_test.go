package plugin

import (
	"encoding/json"
	"math"
	"os"
	"reflect"
	"testing"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

// Match the official cross-SDK conformance tolerance over the complete JSON
// result, rather than checking only the winning model or rounded probability.
func assertFingerprintJSON(t *testing.T, name string, expected, actual any) {
	t.Helper()
	decode := func(v any) any {
		data, _ := json.Marshal(v)
		var out any
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	var compare func(string, any, any)
	compare = func(at string, want, got any) {
		switch w := want.(type) {
		case float64:
			g, ok := got.(float64)
			if !ok || math.Abs(w-g) > 1e-9*math.Max(1, math.Max(math.Abs(w), math.Abs(g))) {
				t.Fatalf("%s %s: got %v want %v", name, at, got, want)
			}
		case []any:
			g, ok := got.([]any)
			if !ok || len(g) != len(w) {
				t.Fatalf("%s %s array mismatch", name, at)
			}
			for i := range w {
				compare(at+"[]", w[i], g[i])
			}
		case map[string]any:
			g, ok := got.(map[string]any)
			if !ok || len(g) != len(w) {
				t.Fatalf("%s %s object mismatch", name, at)
			}
			for k, v := range w {
				if _, ok := g[k]; !ok {
					t.Fatalf("%s missing %s.%s", name, at, k)
				}
				compare(at+"."+k, v, g[k])
			}
		default:
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("%s %s: got %v want %v", name, at, got, want)
			}
		}
	}
	compare("result", decode(expected), decode(actual))
}

func TestFingerprintOfficialParser(t *testing.T) {
	data, err := os.ReadFile("testdata/lm-detector-parse.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Text    string
		Numbers []int
	}
	if err = json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if !reflect.DeepEqual(parseNumbers(c.Text), c.Numbers) {
			t.Fatalf("parser differs: %q", c.Text)
		}
	}
}

func TestFingerprintOfficialResponsesRequest(t *testing.T) {
	data, err := os.ReadFile("testdata/lm-detector-requests.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string
		Prompt string
		Config struct {
			BaseURL     string `json:"base_url"`
			APIKey      string `json:"api_key"`
			Model       string
			API         string
			Stream      bool
			Effort      string
			ServiceTier string          `json:"service_tier"`
			Timeout     json.RawMessage `json:"timeout"`
		}
		Expected json.RawMessage
	}
	if err = json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, c := range cases {
		if c.Config.API != "responses" || len(c.Expected) == 0 {
			continue
		}
		// Our account gateway owns deadlines; these fixtures validate a timeout
		// option the diagnostic API does not expose to callers.
		if len(c.Config.Timeout) > 0 {
			continue
		}
		request, err := lmfpd.BuildRequest(lmfpd.DetectConfig{BaseURL: c.Config.BaseURL, APIKey: c.Config.APIKey, Model: c.Config.Model, API: lmfpd.APIResponses, NoStream: !c.Config.Stream, Effort: c.Config.Effort, ServiceTier: c.Config.ServiceTier}, c.Prompt)
		var expectedError struct {
			Error string `json:"error"`
		}
		if decodeErr := json.Unmarshal(c.Expected, &expectedError); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if expectedError.Error != "" {
			if err == nil || err.Error() != expectedError.Error {
				t.Fatalf("%s: expected error %q, got %v", c.Name, expectedError.Error, err)
			}
			checked++
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		assertFingerprintJSON(t, c.Name, c.Expected, request)
		checked++
	}
	if checked == 0 {
		t.Fatal("no Responses request fixtures checked")
	}
}

func TestFingerprintHistoricalModelVerdict(t *testing.T) {
	// An old rolling alias keeps its original meaning; new runs snapshot the
	// current reference identity and never recompute that verdict on reload.
	r := fingerprintRecord{record: record{Model: "deepseek-flash"}, DetectorRevision: "sha256:9ac93e5e580f5bac887f97a20bfae15d0a3ad08c6372e4b3552fce6708078a80", Attribution: &fingerprintAttribution{Prediction: "deepseek-v4.1-flash-1017"}}
	r.compareModel()
	if r.ModelMatch == nil || !*r.ModelMatch {
		t.Fatal("historical alias changed")
	}
	r.DetectorRevision = detectorRevision
	r.compareModel()
	if !*r.ModelMatch {
		t.Fatal("saved verdict changed")
	}
	n := fingerprintRecord{record: record{Model: "deepseek-flash"}, DetectorRevision: detectorRevision, Attribution: &fingerprintAttribution{Prediction: "deepseek-v4.1-flash-1214"}}
	n.compareModel()
	if n.ModelMatch == nil || !*n.ModelMatch {
		t.Fatal("current alias is outdated")
	}
	explicit := fingerprintRecord{record: record{Model: "deepseek-v4.1-flash-1214"}, DetectorRevision: r.DetectorRevision, Attribution: &fingerprintAttribution{Prediction: "deepseek-v4.1-flash-1017"}}
	explicit.compareModel()
	if explicit.ModelMatch == nil || *explicit.ModelMatch {
		t.Fatal("explicit version was treated as a rolling alias")
	}
}
