package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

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
	if err = json.NewDecoder(&body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if report.replaced != 64 || report.after > 6_000_000 {
		t.Fatalf("unexpected sample result: removed=%d after=%d", report.replaced, report.after)
	}
	// The entire current turn, including all seven new tool images in this
	// sample, must remain exactly as submitted, not just semantically similar.
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var input struct {
		Input []json.RawMessage `json:"input"`
	}
	if err = json.Unmarshal(original, &input); err != nil {
		t.Fatal(err)
	}
	var rewritten []json.RawMessage
	if err = json.Unmarshal(out["input"], &rewritten); err != nil {
		t.Fatal(err)
	}
	lastUser := -1
	for i, item := range input.Input {
		var meta struct {
			Role string `json:"role"`
		}
		json.Unmarshal(item, &meta)
		if meta.Role == "user" {
			lastUser = i
		}
	}
	if lastUser < 0 || len(input.Input) != len(rewritten) {
		t.Fatal("sample turn boundaries changed")
	}
	for i := lastUser; i < len(input.Input); i++ {
		if !bytes.Equal(input.Input[i], rewritten[i]) {
			t.Fatal("current turn changed")
		}
	}
	t.Logf("sample before=%d after=%d historical_tool_images_removed=%d", report.before, report.after, report.replaced)
}
