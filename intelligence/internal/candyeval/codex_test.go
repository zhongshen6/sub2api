package plugin

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCodexTurnIsCleanAndIndependent(t *testing.T) {
	request, headers := codexTurn("auth", "gpt-6.3-astra", "low", "", "ciallo")
	if len(request.Input) != 1 || request.Input[0].Role != "user" || request.Input[0].Content[0].Text != "ciallo" || request.Instructions != defaultTestInstructions {
		t.Fatalf("test includes unrelated context: %+v", request)
	}
	encoded, _ := json.Marshal(request)
	// A single user message must not drag in any captured client scaffolding.
	for _, forbidden := range []string{"additional_tools", "environment_context", "client_metadata", "base_instructions", "previous_response_id", "developer", "\"tools\""} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("unexpected client context: %s", forbidden)
		}
	}
	again, _ := codexTurn("auth", "gpt-6.3-astra", "", "", "q")
	_, nextHeaders := codexTurn("auth", "gpt-6.3-astra", "", "", "q")
	if !request.Stream || request.Store || request.Reasoning.Effort != "low" || again.Reasoning != nil || headers.Get("Session-Id") == nextHeaders.Get("Session-Id") {
		t.Fatal("test options or fresh session lost")
	}
}

func TestCodexTurnKeepsOnlyExplicitInstructions(t *testing.T) {
	request, _ := codexTurn("auth", "m", "", "Return SVG only.", "draw")
	if request.Instructions != defaultTestInstructions+"\nReturn SVG only." || len(request.Input) != 1 {
		t.Fatalf("explicit test instruction changed: %+v", request)
	}
}
