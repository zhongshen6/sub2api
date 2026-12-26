package main

import (
	"encoding/json"
	"strings"
)

type promptInsertion struct {
	offset int64
	value  string
}

// The appended value is a normal text content part. It does not enter system
// instructions, tool definitions, tool output, or any earlier message.
func promptBlock(path, prompt string) string {
	kind := "text"
	if strings.HasSuffix(path, "/responses") || strings.HasSuffix(path, "/responses/compact") {
		kind = "input_text"
	}
	encoded, _ := json.Marshal(prompt)
	return `{"type":"` + kind + `","text":` + string(encoded) + `}`
}

func promptInsertionFor(scanner *imageScanner, path, prompt string) (promptInsertion, bool) {
	if prompt == "" || scanner.lastUserContent == nil {
		return promptInsertion{}, false
	}
	content := *scanner.lastUserContent
	if content.array {
		prefix := ""
		if !content.empty {
			prefix = ","
		}
		return promptInsertion{offset: content.end - 1, value: prefix + promptBlock(path, prompt)}, true
	}
	if content.stringValue {
		// Keep string-form content string-form so simple clients see the same
		// protocol shape, with only a newline and the configured text added.
		encoded, _ := json.Marshal("\n" + prompt)
		return promptInsertion{offset: content.end - 1, value: string(encoded[1 : len(encoded)-1])}, true
	}
	return promptInsertion{}, false
}
