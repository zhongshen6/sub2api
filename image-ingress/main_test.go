package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// History filtering applies to every model. These requests also exercise role
// fields after content and ensure nested tool data is never treated as a part.
func TestHistoryPolicy(t *testing.T) {
	cases := []struct {
		name, body string
		removed    int
		contains   string
	}{
		{"responses", `{"input":[{"content":[{"type":"input_image","image_url":"old"}],"role":"user"},{"role":"user","content":[{"type":"input_image","file_id":"current"}]}],"model":"gpt-6.1-sol"}`, 1, `"file_id":"current"`},
		{"text_only_latest", `{"model":"gpt-6.1-sol","input":[{"role":"user","content":[{"type":"input_image","file_id":"old"}]},{"role":"user","content":[{"type":"input_text","text":"hello"}]}]}`, 1, `"text":"hello"`},
		{"chat", `{"model":"gpt-6.1-sol","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"old","detail":"high"}}]},{"role":"user","content":[{"type":"image_url","image_url":{"url":"new"}}]}]}`, 1, `"url":"new"`},
		{"anthropic", `{"model":"gpt-6.1-sol","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"old"}}]},{"role":"user","content":"hello"}]}`, 1, `"content":"hello"`},
		{"other_model", `{"model":"gpt-6.2-sol","input":[{"role":"user","content":[{"type":"input_image","image_url":"old"}]},{"role":"user","content":"new"}]}`, 1, ""},
		{"alias", `{"model":"gpt-6.1-sol-test","input":[{"role":"user","content":[{"type":"input_image","image_url":"old"}]},{"role":"user","content":"new"}]}`, 1, ""},
		{"deepseek", `{"model":"deepseek-v4","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"old"}}]},{"role":"user","content":"new"}]}`, 1, ""},
		{"claude", `{"model":"claude-sonnet","messages":[{"role":"user","content":[{"type":"image","source":{"data":"old"}}]},{"role":"user","content":"new"}]}`, 1, ""},
		{"tool_data", `{"model":"gpt-6.1-sol","input":[{"type":"function_call_output","output":{"type":"input_image","image_url":"tool"}},{"role":"user","content":"new"}],"tools":[{"type":"input_image","image_url":"schema"}]}`, 0, ""},
		{"invalid", `{"model":"gpt-6.1-sol","input":[{"content":[{"type":"input_image","image_url":"old"}],"role":"user"}],}`, 0, ""},
		{"opaque_context", `{"model":"gpt-6.1-sol","input":[{"type":"reasoning","encrypted_content":"secret-opaque"},{"type":"compaction","encrypted_content":"compact-opaque"},{"role":"user","content":[{"type":"input_image","image_url":"old"}]},{"role":"user","content":"latest"}]}`, 1, `"encrypted_content":"compact-opaque"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			report, err := transform(strings.NewReader(tc.body), &output, t.TempDir(), defaultMemoryLimit, nil)
			if tc.name == "invalid" {
				if err == nil {
					t.Fatal("invalid JSON accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			b := output.Bytes()
			if report.replaced != tc.removed {
				t.Fatalf("removed=%d want=%d", report.replaced, tc.removed)
			}
			if tc.removed == 0 && string(b) != tc.body {
				t.Fatal("nonmatching bytes changed")
			}
			if tc.removed > 0 && (!json.Valid(b) || bytes.Contains(b, []byte(`"old"`))) {
				t.Fatal("image not removed or invalid JSON")
			}
			if !strings.Contains(string(b), tc.contains) {
				t.Fatal("retained field lost")
			}
			if int64(len(b)) != report.after {
				t.Fatal("length mismatch")
			}
		})
	}
}

func encode(t *testing.T, b []byte, enc string) []byte {
	t.Helper()
	var buf bytes.Buffer
	switch enc {
	case "gzip":
		w := gzip.NewWriter(&buf)
		w.Write(b)
		w.Close()
	case "zstd":
		w, err := zstd.NewWriter(&buf)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(b)
		w.Close()
	default:
		return b
	}
	return buf.Bytes()
}

func TestEncodedForwardingAndIdentity(t *testing.T) {
	for _, enc := range []string{"identity", "gzip", "zstd"} {
		for _, model := range []string{"gpt-6.1-sol", "gpt-6.2-sol"} {
			t.Run(enc+model, func(t *testing.T) {
				body := []byte(`{"model":"` + model + `","input":[{"role":"user","content":[{"type":"input_image","image_url":"old"}]},{"role":"user","content":"new"}]}`)
				wire := encode(t, body, enc)
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					got, _ := io.ReadAll(r.Body)
					if r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("X-Forwarded-For") != "198.51.100.4" || r.Header.Get("X-Real-IP") != "198.51.100.4" {
						t.Error("authentication/client identity changed")
					}
					if r.Header.Get("Content-Encoding") != "" || !json.Valid(got) || bytes.Contains(got, []byte(`"old"`)) {
						t.Error("rewrite failed")
					}
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, "data: done\n\n")
				}))
				defer up.Close()
				u, _ := url.Parse(up.URL)
				relay := httptest.NewServer(handler(u, t.TempDir(), http.DefaultTransport, &counters{}, nil))
				defer relay.Close()
				req, _ := http.NewRequest("POST", relay.URL+"/v1/responses", bytes.NewReader(wire))
				req.Header.Set("Content-Encoding", enc)
				req.Header.Set("Authorization", "Bearer test")
				req.Header.Set("X-Forwarded-For", "198.51.100.4")
				req.Header.Set("X-Real-IP", "198.51.100.4")
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				if res.StatusCode != 200 {
					t.Fatal(res.Status)
				}
				b, _ := io.ReadAll(res.Body)
				if string(b) != "data: done\n\n" {
					t.Fatal("stream changed")
				}
			})
		}
	}
}

func TestStreamingIsImmediate(t *testing.T) {
	release := make(chan struct{}, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
	}))
	u, _ := url.Parse(up.URL)
	relay := httptest.NewServer(handler(u, t.TempDir(), http.DefaultTransport, &counters{}, nil))
	defer func() { close(release); relay.Close(); up.Close() }()
	client := http.Client{Timeout: 2 * time.Second}
	res, err := client.Post(relay.URL+"/v1/responses", "application/json", strings.NewReader(`{"model":"gpt-6.1-sol","input":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b := make([]byte, 13)
	if _, err = io.ReadFull(res.Body, b); err != nil {
		t.Fatal(err)
	}
	if string(b) != "data: first\n\n" {
		t.Fatal("first event unavailable")
	}
	// Release before server cleanup, otherwise the deliberately blocked mock
	// would keep the test server open regardless of the relay's streaming.
	release <- struct{}{}
}

// Decoding preserves the exact JSON bytes of a current image, even without edits.
func TestCurrentImageDecodedPassthrough(t *testing.T) {
	for _, enc := range []string{"identity", "gzip", "zstd"} {
		t.Run(enc, func(t *testing.T) {
			body := []byte(`{"model":"any-model","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"current"}}]}]}`)
			wire := encode(t, body, enc)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got, _ := io.ReadAll(r.Body)
				if !bytes.Equal(got, body) || r.Header.Get("Content-Encoding") != "" {
					t.Error("current image request changed")
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer up.Close()
			u, _ := url.Parse(up.URL)
			relay := httptest.NewServer(handler(u, t.TempDir(), http.DefaultTransport, &counters{}, nil))
			defer relay.Close()
			req, _ := http.NewRequest("POST", relay.URL+"/v1/chat/completions", bytes.NewReader(wire))
			req.Header.Set("Content-Encoding", enc)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusNoContent {
				t.Fatal(res.Status)
			}
		})
	}
}
