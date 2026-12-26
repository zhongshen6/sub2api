package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestPromptAppendsOnlyToLatestUserContent(t *testing.T) {
	cases := []struct {
		name, path, body, want string
	}{
		{
			name: "responses array",
			path: "/v1/responses",
			body: `{"input":[{"role":"user","content":[{"type":"input_text","text":"old"}]},{"role":"user","content":[{"type":"input_text","text":"new"}]}]}`,
			want: `"text":"new"},{"type":"input_text","text":"route"`,
		},
		{
			name: "chat string",
			path: "/v1/chat/completions",
			body: `{"messages":[{"role":"user","content":"old"},{"role":"user","content":"new"}]}`,
			want: `"content":"new\nroute"`,
		},
		{
			name: "anthropic array",
			path: "/v1/messages",
			body: `{"messages":[{"role":"user","content":[{"type":"text","text":"new"}]}]}`,
			want: `"text":"route"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			report, err := transformWithPrompt(strings.NewReader(tc.body), &out, t.TempDir(), defaultMemoryLimit, nil, tc.path, "route")
			if err != nil {
				t.Fatal(err)
			}
			if !report.promptAppended || !bytes.Contains(out.Bytes(), []byte(tc.want)) {
				t.Fatalf("prompt not appended: %s", out.String())
			}
			if !json.Valid(out.Bytes()) {
				t.Fatal("rewritten body is not valid JSON")
			}
		})
	}
}
