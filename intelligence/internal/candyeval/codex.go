package plugin

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
)

const defaultTestInstructions = "Follow the user's instructions."

// Keep every test's task-specific instruction after the shared minimal prefix.
func testInstructions(instructions string) string {
	instructions = strings.TrimSpace(instructions)
	if instructions == "" {
		return defaultTestInstructions
	}
	if instructions == defaultTestInstructions || strings.HasPrefix(instructions, defaultTestInstructions+"\n") {
		return instructions
	}
	return defaultTestInstructions + "\n" + instructions
}

// Diagnostic requests start from an empty conversation, without client tools,
// captured environment messages or a coding-agent system prompt.
type codexRequest struct {
	Model        string          `json:"model"`
	Stream       bool            `json:"stream"`
	Store        bool            `json:"store"`
	Instructions string          `json:"instructions"`
	Input        []codexItem     `json:"input"`
	Reasoning    *codexReasoning `json:"reasoning,omitempty"`
}

type codexItem struct {
	Type    string         `json:"type"`
	Role    string         `json:"role"`
	Content []codexContent `json:"content"`
}

type codexContent struct {
	Type       string      `json:"type"`
	Text       string      `json:"text,omitempty"`
	InputAudio *inputAudio `json:"input_audio,omitempty"`
}

type codexReasoning struct {
	Effort string `json:"effort"`
}

// The builder includes only explicit test instructions, such as SVG output
// requirements. Sub2API then applies its normal account forwarding policies.
func codexTurn(_ string, model, effort, instructions, prompt string) (codexRequest, http.Header) {
	instructions = testInstructions(instructions)
	request := codexRequest{
		Model: model, Stream: true, Store: false, Instructions: instructions,
		Input: []codexItem{{Type: "message", Role: "user", Content: []codexContent{{Type: "input_text", Text: prompt}}}},
	}
	if effort != "" {
		request.Reasoning = &codexReasoning{Effort: effort}
	}
	return request, codexHeaders()
}

// Share only transport headers; fingerprint requests use the official Dubias
// builder rather than this application's turn format.
func codexHeaders() http.Header {
	// A fresh transport session prevents separate tests sharing turn state.
	var session [16]byte
	if _, err := rand.Read(session[:]); err != nil {
		panic(err)
	}
	headers := http.Header{
		"Accept": {"text/event-stream"}, "Content-Type": {"application/json"},
		// Retain the known transport identity for Codex-only accounts. This
		// does not add instructions, tools or any messages to the body.
		"User-Agent": {"codex-tui/0.163.0 (Debian 13.0.0; x86_64) xterm-ghostty (codex-tui; 0.163.0)"},
		"Originator": {"codex-tui"},
		"Session-Id": {hex.EncodeToString(session[:])},
	}
	return headers
}
