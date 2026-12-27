package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

// File references share the inline-image quota. Results at or below the limit
// must remain byte-for-byte intact, including their ordering.
func TestToolImageAllowanceBoundaries(t *testing.T) {
	for count := 0; count <= 7; count++ {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			parts := make([]string, count)
			for i := range parts {
				parts[i] = fmt.Sprintf(`{"type":"input_image","file_id":"image-%d"}`, i)
			}
			body := `{"input":[{"type":"function_call_output","output":[` + strings.Join(parts, ",") + `]}]}`
			var output bytes.Buffer
			report, err := transform(strings.NewReader(body), &output, t.TempDir(), defaultMemoryLimit, nil)
			if err != nil || report.replaced != max(count-3, 0) {
				t.Fatalf("count=%d removed=%d err=%v", count, report.replaced, err)
			}
			for i := range parts {
				wantKept := i >= count-3
				if strings.Contains(output.String(), fmt.Sprintf(`"file_id":"image-%d"`, i)) != wantKept {
					t.Fatalf("wrong image retained: %d", i)
				}
			}
			if count <= 3 && output.String() != body {
				t.Fatal("small tool result changed")
			}
		})
	}
}

// The proxy must apply both rewrites to compressed bodies and keep valid SSE.
func TestToolImageCapWithPromptAndCompression(t *testing.T) {
	body := `{"input":[{"role":"user","content":"question"},{"type":"function_call_output","call_id":"a","output":[{"type":"input_image","image_url":"drop"},{"type":"input_image","image_url":"keep-1"},{"type":"input_image","image_url":"keep-2"},{"type":"input_image","image_url":"keep-3"}]}]}`
	for _, encoding := range []string{"identity", "gzip", "zstd"} {
		t.Run(encoding, func(t *testing.T) {
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got, err := io.ReadAll(r.Body)
				want := strings.Replace(body, `"question"`, `"question\nextra"`, 1)
				want = strings.Replace(want, `{"type":"input_image","image_url":"drop"}`, `{"type":"input_text","text":"[历史图片已移除]"}`, 1)
				if err != nil || string(got) != want || !json.Valid(got) {
					t.Error("tool cap and prompt did not compose correctly")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: done\n\n")
			}))
			defer origin.Close()
			target, _ := url.Parse(origin.URL)
			settings := &runtimeSettings{data: runtimeConfig{MemoryMiB: 20, AppendPromptEnabled: true, AppendPrompt: "extra"}}
			proxy := httptest.NewServer(handlerWithRuntime(target, t.TempDir(), http.DefaultTransport, &counters{}, nil, settings, nil))
			defer proxy.Close()
			req, _ := http.NewRequest(http.MethodPost, proxy.URL+"/v1/responses", bytes.NewReader(encode(t, []byte(body), encoding)))
			req.Header.Set("Content-Encoding", encoding)
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			data, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != 200 || string(data) != "data: done\n\n" {
				t.Fatal("SSE forwarding changed")
			}
		})
	}
}

// Exercise multiple tool results, mixed user attachments and field ordering.
// Exact byte comparisons also protect text, call IDs and opaque state.
func TestLatestThreeCurrentToolImages(t *testing.T) {
	cases := []struct{ name, body, imageType string }{
		{"responses", `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"historical"}]},{"role":"user","content":[{"type":"input_image","image_url":"user-current"}]},{"call_id":"a","output":[{"type":"input_image","image_url":"tool-1"},{"type":"input_image","image_url":"tool-2"}],"type":"custom_tool_call_output"},{"type":"reasoning","encrypted_content":"opaque"},{"type":"function_call_output","call_id":"b","output":[{"type":"input_image","image_url":"tool-3"},{"type":"input_image","image_url":"tool-4"},{"type":"input_image","image_url":"tool-5"}]}]}`, "input_image"},
		{"chat", `{"messages":[{"role":"tool","content":[{"type":"image_url","image_url":"historical"}]},{"role":"user","content":[{"type":"image_url","image_url":"user-current"}]},{"content":[{"type":"image_url","image_url":"tool-1"},{"type":"image_url","image_url":"tool-2"}],"role":"tool"},{"role":"tool","content":[{"type":"image_url","image_url":"tool-3"},{"type":"image_url","image_url":"tool-4"},{"type":"image_url","image_url":"tool-5"}]}]}`, "image_url"},
		{"anthropic", `{"messages":[{"role":"user","content":[{"type":"image","image_url":"historical"}]},{"content":[{"type":"image","image_url":"user-current"},{"type":"tool_result","tool_use_id":"a","content":[{"type":"image","image_url":"tool-1"},{"type":"image","image_url":"tool-2"}]},{"content":[{"type":"image","image_url":"tool-3"},{"type":"image","image_url":"tool-4"},{"type":"image","image_url":"tool-5"}],"type":"tool_result","tool_use_id":"b"}],"role":"user"}]}`, "image"},
		{"no_user_boundary", `{"input":[{"type":"custom_tool_call_output","output":[{"type":"input_image","image_url":"tool-1"},{"type":"input_image","image_url":"tool-2"},{"type":"input_image","image_url":"tool-3"},{"type":"input_image","image_url":"tool-4"},{"type":"input_image","image_url":"tool-5"}]}]}`, "input_image"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			markerType := "text"
			if tc.imageType == "input_image" {
				markerType = "input_text"
			}
			want := tc.body
			removed := 0
			for _, name := range []string{"historical", "tool-1", "tool-2"} {
				image := `{"type":"` + tc.imageType + `","image_url":"` + name + `"}`
				if strings.Contains(want, image) {
					want = strings.ReplaceAll(want, image, `{"type":"`+markerType+`","text":"[历史图片已移除]"}`)
					removed++
				}
			}
			var output bytes.Buffer
			report, err := transform(strings.NewReader(tc.body), &output, t.TempDir(), defaultMemoryLimit, nil)
			if err != nil || report.replaced != removed || output.String() != want || !json.Valid(output.Bytes()) {
				t.Fatalf("policy mismatch: removed=%d want=%d err=%v", report.replaced, removed, err)
			}
		})
	}
}

// Field order varies between clients. Match typed result arrays without ever
// interpreting text output, tool arguments or arbitrary JSON as image objects.
func TestToolHistoryImages(t *testing.T) {
	cases := []struct {
		name, body string
		removed    int
	}{
		{"custom", `{"input":[{"output":[{"type":"input_image","image_url":"old"}],"type":"custom_tool_call_output"},{"role":"user","content":"new"},{"type":"custom_tool_call_output","output":[{"type":"input_image","image_url":"current"}]}]}`, 1},
		{"function_file", `{"input":[{"type":"function_call_output","output":[{"type":"input_image","file_id":"old"}]},{"role":"user","content":"new"},{"type":"function_call_output","output":[{"type":"input_image","file_id":"current"}]}]}`, 1},
		{"chat_tool", `{"messages":[{"content":[{"type":"image_url","image_url":{"url":"old"}}],"role":"tool"},{"role":"user","content":"new"},{"content":[{"type":"image_url","image_url":{"url":"current"}}],"role":"tool"}]}`, 1},
		{"anthropic_tool", `{"messages":[{"role":"user","content":[{"content":[{"type":"image","source":{"type":"base64","data":"old"}}],"type":"tool_result"}]},{"role":"user","content":[{"type":"tool_result","content":[{"type":"image","source":{"data":"current"}}]}]}]}`, 1},
		{"no_boundary", `{"input":[{"type":"custom_tool_call_output","output":[{"type":"input_image","image_url":"current"}]}]}`, 0},
		{"text_and_arguments", `{"input":[{"type":"function_call_output","output":"{\"type\":\"input_image\",\"image_url\":\"keep\"}"},{"type":"function_call","output":[{"type":"input_image","image_url":"keep"}]},{"role":"user","content":"new"}]}`, 0},
		{"latest_user_tool_results", `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"current"}]},{"type":"custom_tool_call_output","output":[{"type":"input_image","image_url":"current"}]}]}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			report, err := transform(strings.NewReader(tc.body), &output, t.TempDir(), defaultMemoryLimit, nil)
			if err != nil {
				t.Fatal(err)
			}
			out := output.Bytes()
			if report.replaced != tc.removed {
				t.Fatalf("removed %d want %d", report.replaced, tc.removed)
			}
			if !json.Valid(out) || (tc.removed > 0 && bytes.Contains(out, []byte(`"old"`))) {
				t.Fatal("history image remains or JSON invalid")
			}
			if strings.Count(string(out), "current") != strings.Count(tc.body, "current") {
				t.Fatal("current tool image changed")
			}
			if tc.removed == 0 && string(out) != tc.body {
				t.Fatal("unrelated payload changed")
			}
		})
	}
}

// Optional real sample verification prints only sizes, never user content.
func TestSavedToolImageSample(t *testing.T) {
	path := os.Getenv("SUB2_SAMPLE_PATH")
	if path == "" {
		t.Skip("no offline sample supplied")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var body bytes.Buffer
	report, err := transform(f, &body, t.TempDir(), defaultMemoryLimit, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]json.RawMessage
	if err = json.NewDecoder(bytes.NewReader(body.Bytes())).Decode(&out); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	scan := func(data []byte) *imageScanner {
		s := &imageScanner{r: bufio.NewReader(bytes.NewReader(data)), message: -1, lastUser: -1}
		if _, err := s.value(0, rootValue); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before, after := scan(original), scan(body.Bytes())
	var wanted []imageSpan
	toolKept := 0
	// Derive the expected image objects independently of transform's cutoff.
	for i := len(before.images) - 1; i >= 0; i-- {
		span := before.images[i]
		if !span.tool && span.message == before.lastUser {
			wanted = append(wanted, span)
		} else if span.tool && (before.lastUser < 0 || span.message >= before.lastUser) && toolKept < 3 {
			wanted = append(wanted, span)
			toolKept++
		}
	}
	if len(after.images) != len(wanted) || report.replaced != len(before.images)-len(wanted) {
		t.Fatal("sample image retention count differs")
	}
	for i, span := range after.images {
		old := wanted[len(wanted)-1-i]
		if !bytes.Equal(original[old.start:old.end], body.Bytes()[span.start:span.end]) {
			t.Fatal("retained image or image order changed")
		}
	}
	// Replacing every image in each version must leave identical other bytes.
	normalize := func(data []byte, spans []imageSpan) []byte {
		var out bytes.Buffer
		var cursor int64
		for _, span := range spans {
			out.Write(data[cursor:span.start])
			out.WriteString(span.value)
			cursor = span.end
		}
		out.Write(data[cursor:])
		return out.Bytes()
	}
	if !bytes.Equal(normalize(original, before.images), normalize(body.Bytes(), after.images)) {
		t.Fatal("non-image request data changed")
	}
	t.Logf("sample before=%d after=%d removed=%d tool_images_retained=%d", report.before, report.after, report.replaced, toolKept)
}
