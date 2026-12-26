package plugin

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Decode independently of the generator to detect accidental changes to the
// requested sentence, including its apostrophe, punctuation and numbers.
func TestFingerprintEncodingLibrary(t *testing.T) {
	if len(fingerprintEncodings) != 10 {
		t.Fatal("expected ten encodings")
	}
	reverse := func(s string) string {
		r := []rune(s)
		slices.Reverse(r)
		return string(r)
	}
	seen := map[string]bool{}
	for _, e := range fingerprintEncodings {
		t.Run(e.ID, func(t *testing.T) {
			_, text, ok := strings.Cut(e.Prompt, "<task>\n")
			if !ok || seen[e.ID] {
				t.Fatal("invalid or duplicate encoding")
			}
			seen[e.ID] = true
			text = strings.TrimSuffix(text, "\n</task>")
			var decoded string
			var err error
			switch e.ID {
			case "base64":
				b, decodeErr := base64.StdEncoding.DecodeString(text)
				decoded, err = string(b), decodeErr
			case "hex":
				b, decodeErr := hex.DecodeString(text)
				decoded, err = string(b), decodeErr
			case "percent":
				decoded, err = url.PathUnescape(text)
			case "binary", "decimal":
				base := 10
				if e.ID == "binary" {
					base = 2
				}
				for _, part := range strings.Fields(text) {
					n, decodeErr := strconv.ParseUint(part, base, 8)
					if decodeErr != nil {
						t.Fatal(decodeErr)
					}
					decoded += string(byte(n))
				}
			case "reverse":
				decoded = reverse(text)
			case "reverse-words":
				words := strings.Split(text, " ")
				for i := range words {
					words[i] = reverse(words[i])
				}
				decoded = strings.Join(words, " ")
			case "rot18", "atbash", "rot47":
				// These encodings are involutions: applying the same substitution
				// twice restores the exact source sentence.
				from, to := "", ""
				switch e.ID {
				case "rot18":
					from = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
					to = "nopqrstuvwxyzabcdefghijklmNOPQRSTUVWXYZABCDEFGHIJKLM5678901234"
				case "atbash":
					from = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
					to = reverse(from[:26]) + reverse(from[26:52]) + reverse(from[52:])
				case "rot47":
					for c := byte(33); c <= 126; c++ {
						from += string(c)
					}
					to = from[47:] + from[:47]
				}
				decoded = strings.Map(func(r rune) rune {
					if i := strings.IndexRune(from, r); i >= 0 {
						return rune(to[i])
					}
					return r
				}, text)
			default:
				t.Fatal("unknown encoding")
			}
			if err != nil || decoded != fingerprintPlainPrompt {
				t.Fatalf("decoded %q: %v", decoded, err)
			}
		})
	}
}

func TestFingerprintSelectedPromptUsesExistingExecutor(t *testing.T) {
	setupTest(t)
	const injection = "ciallo\nsample"
	challenges := configuredFingerprintChallenges("encoded", injection)
	if len(challenges) != fingerprintTarget {
		t.Fatal("request count changed")
	}
	seen := map[string]bool{}
	suffix := "\n" + fingerprintInjectionPrefix + injection + ")"
	for _, c := range challenges {
		if c.ExpectedCount != 300 || seen[c.Prompt] || !strings.HasSuffix(c.Prompt, suffix) {
			t.Fatalf("unexpected challenge: %+v", c)
		}
		seen[c.Prompt] = true
	}
	previous := modelDispatch
	t.Cleanup(func() { modelDispatch = previous })
	modelDispatch = func(_ context.Context, _ credential, model string, body any, _ http.Header) (modelResponse, error) {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		var request struct {
			Input []struct {
				Role    string
				Content string
			}
		}
		if json.Unmarshal(b, &request) != nil || len(request.Input) != 1 || request.Input[0].Role != "user" ||
			request.Input[0].Content != challenges[0].Prompt || model != "test-model" {
			t.Fatalf("incorrect forwarded request: %s", b)
		}
		return modelResponse{Answer: strings.Repeat("42,", 300)}, nil
	}
	sample, _, err := collectFingerprintSample(context.Background(), credential{ID: "a"}, "test-model", challenges[0])
	if err != nil || sample.Attempts != 1 || sample.Parsed != 300 || sample.Prompt != challenges[0].Prompt {
		t.Fatalf("sample changed: %+v %v", sample, err)
	}
	// The original mode still uses Dubias's random questions and only appends
	// the selected suffix; removing injection needs no special scorer.
	for _, c := range configuredFingerprintChallenges("original", injection) {
		if c.ExpectedCount < 292 || c.ExpectedCount > 332 || !strings.HasSuffix(c.Prompt, suffix) {
			t.Fatal("original challenge was replaced")
		}
	}
}

func TestFingerprintPromptLibraryPersistence(t *testing.T) {
	setupTest(t)
	call := func(method, text string) managementResponse {
		body, _ := json.Marshal(map[string]string{"text": text})
		return handleManagement(managementRequest{Method: method, Path: managementBase + "/fingerprint/prompts", Body: body})
	}
	for _, text := range []string{"ciallo", "pelican", "ciallo"} {
		if response := call(http.MethodPost, text); response.StatusCode != http.StatusOK {
			t.Fatal(string(response.Body))
		}
	}
	records, loaded = emptyState(), false
	loadState()
	if !slices.Equal(records.FingerprintPrompts, []string{"ciallo", "pelican"}) {
		t.Fatal("library was not saved")
	}
	if response := clearRecordsResponse("all"); response.StatusCode != http.StatusOK || len(records.FingerprintPrompts) != 2 {
		t.Fatal("clearing history removed the library")
	}
	if response := call(http.MethodDelete, "ciallo"); response.StatusCode != http.StatusOK {
		t.Fatal(string(response.Body))
	}
	records, loaded = emptyState(), false
	loadState()
	if !slices.Equal(records.FingerprintPrompts, []string{"pelican"}) {
		t.Fatal("deletion was not saved")
	}
}
