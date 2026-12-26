package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
)

type imageSpan struct {
	start, end int64
	message    int
	value      string
	tool       bool
}

type imageReport struct {
	before, after int64
	replaced      int
}

type jsonValue struct {
	start, end  int64
	text        string
	stringValue bool
	array       bool
	empty       bool
	url         *jsonValue
}

// Scan sequentially. In particular, never decode Base64 image strings
// into Go strings: a large attachment must not become several heap copies.
type imageScanner struct {
	r               *bufio.Reader
	offset          int64
	message         int
	nextMessage     int
	lastUser        int
	lastUserContent *jsonValue
	images          []imageSpan
	onMessage       func(jsonValue, string) error
}

func (s *imageScanner) take() (byte, error) {
	b, err := s.r.ReadByte()
	if err == nil {
		s.offset++
	}
	return b, err
}

func (s *imageScanner) peek() (byte, error) {
	b, err := s.r.Peek(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (s *imageScanner) space() error {
	for {
		b, err := s.peek()
		if err != nil {
			return err
		}
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			return nil
		}
		_, _ = s.take()
	}
}

func (s *imageScanner) quoted() (jsonValue, error) {
	// Retain only short labels such as role/type, never attachment contents.
	v := jsonValue{start: s.offset, stringValue: true}
	_, _ = s.take()
	small := []byte{'"'}
	keep := true
	for {
		if !keep {
			// Scan long payloads in the existing read buffer. Stop before any
			// quote, escape or control byte so normal validation still applies.
			if s.r.Buffered() == 0 {
				if _, err := s.r.Peek(1); err != nil {
					return v, err
				}
			}
			chunk, _ := s.r.Peek(s.r.Buffered())
			n := plainStringPrefix(chunk)
			_, _ = s.r.Discard(n)
			s.offset += int64(n)
			if n == len(chunk) {
				continue
			}
		}
		b, err := s.take()
		if err != nil {
			return v, err
		}
		if keep {
			small = append(small, b)
			if len(small) > 256 {
				keep = false
			}
		}
		if b == '"' {
			v.end = s.offset
			if keep {
				if err := json.Unmarshal(small, &v.text); err != nil {
					return v, err
				}
			}
			return v, nil
		}
		if b < 0x20 {
			return v, fmt.Errorf("control character in JSON string")
		}
		if b != '\\' {
			continue
		}
		b, err = s.take()
		if err != nil {
			return v, err
		}
		if keep {
			small = append(small, b)
		}
		if b == 'u' {
			for i := 0; i < 4; i++ {
				h, err := s.take()
				if err != nil {
					return v, err
				}
				if !(h >= '0' && h <= '9' || h >= 'a' && h <= 'f' || h >= 'A' && h <= 'F') {
					return v, fmt.Errorf("invalid JSON unicode escape")
				}
				if keep {
					small = append(small, h)
				}
			}
		} else if b != '"' && b != '\\' && b != '/' && b != 'b' && b != 'f' && b != 'n' && b != 'r' && b != 't' {
			return v, fmt.Errorf("invalid JSON escape")
		}
	}
}

// Plain bytes have no JSON structural meaning inside a string. This scan
// neither decodes nor copies their contents and is independent of block size.
func plainStringPrefix(p []byte) int {
	const ones uint64 = 0x0101010101010101
	const high uint64 = 0x8080808080808080
	i := 0
	// Check eight bytes with safe, unaligned loads. A borrow may produce a
	// false positive, so every candidate word is rescanned byte by byte.
	for len(p)-i >= 8 {
		x := binary.LittleEndian.Uint64(p[i:])
		quote := x ^ 0x2222222222222222
		slash := x ^ 0x5c5c5c5c5c5c5c5c
		if (((quote-ones)&^quote)|((slash-ones)&^slash)|((x-0x2020202020202020)&^x))&high != 0 {
			break
		}
		i += 8
	}
	for ; i < len(p); i++ {
		b := p[i]
		if b == '"' || b == '\\' || b < 0x20 {
			return i
		}
	}
	return len(p)
}

const (
	ordinaryValue = iota
	rootValue
	messageArray
	messageValue
	contentArray
	contentPart
	toolOutputArray
	toolOutputPart
)

func (s *imageScanner) value(depth, kind int) (jsonValue, error) {
	if depth > 256 {
		return jsonValue{}, fmt.Errorf("JSON nesting too deep")
	}
	if err := s.space(); err != nil {
		return jsonValue{}, err
	}
	b, _ := s.peek()
	if b == '"' {
		return s.quoted()
	}
	v := jsonValue{start: s.offset}
	if b == '{' {
		return s.object(depth, kind)
	}
	if b == '[' {
		v.array = true
		// Only direct input/messages children establish message boundaries.
		_, _ = s.take()
		if err := s.space(); err != nil {
			return v, err
		}
		if b, _ = s.peek(); b == ']' {
			_, _ = s.take()
			v.end = s.offset
			v.empty = true
			return v, nil
		}
		for {
			child := ordinaryValue
			if kind == messageArray {
				child = messageValue
			} else if kind == contentArray {
				child = contentPart
			} else if kind == toolOutputArray {
				child = toolOutputPart
			}
			if _, err := s.value(depth+1, child); err != nil {
				return v, err
			}
			if err := s.space(); err != nil {
				return v, err
			}
			b, _ = s.take()
			if b == ']' {
				v.end = s.offset
				return v, nil
			}
			if b != ',' {
				return v, fmt.Errorf("invalid JSON array separator")
			}
		}
	}
	// Scalars are tiny except numbers; cap capture without allocating per byte.
	var scalar [256]byte
	n := 0
	for {
		b, err := s.peek()
		if err == io.EOF || b == ',' || b == ']' || b == '}' || b == ' ' || b == '\n' || b == '\r' || b == '\t' {
			break
		}
		if err != nil || n == len(scalar) {
			return v, fmt.Errorf("invalid JSON scalar")
		}
		scalar[n], _ = s.take()
		n++
	}
	if n == 0 || !json.Valid(scalar[:n]) {
		return v, fmt.Errorf("invalid JSON scalar")
	}
	v.end = s.offset
	return v, nil
}

func (s *imageScanner) object(depth, kind int) (jsonValue, error) {
	v := jsonValue{start: s.offset}
	previous := s.message
	firstImage := len(s.images)
	if kind == messageValue {
		// Restore the parent scope even when malformed JSON stops the scan.
		s.message = s.nextMessage
		s.nextMessage++
		defer func() { s.message = previous }()
	}
	_, _ = s.take()
	var role, typ string
	var direct, nested *jsonValue
	var content *jsonValue
	fileID := false
	for first := true; ; first = false {
		if err := s.space(); err != nil {
			return v, err
		}
		b, _ := s.peek()
		if first && b == '}' {
			_, _ = s.take()
			break
		}
		if b != '"' {
			return v, fmt.Errorf("invalid JSON object key")
		}
		key, err := s.quoted()
		if err != nil {
			return v, err
		}
		if err := s.space(); err != nil {
			return v, err
		}
		if b, _ = s.take(); b != ':' {
			return v, fmt.Errorf("invalid JSON object separator")
		}
		child := ordinaryValue
		if kind == rootValue && (key.text == "input" || key.text == "messages") {
			child = messageArray
		} else if kind == messageValue && key.text == "content" {
			child = contentArray
		} else if kind == messageValue && key.text == "output" {
			// Validate the item's type after parsing: type can follow output.
			child = toolOutputArray
		} else if kind == contentPart && key.text == "content" {
			// Anthropic tool_result wraps typed image parts in content.
			child = toolOutputArray
		}
		field, err := s.value(depth+1, child)
		if err != nil {
			return v, err
		}
		switch key.text {
		case "role":
			role = field.text
		case "type":
			typ = field.text
		case "image_url":
			if field.stringValue {
				direct = &field
			} else {
				nested = field.url
			}
		case "url":
			if field.stringValue {
				v.url = &field
			}
		case "file_id":
			fileID = true
		case "content":
			content = &field
		}
		if err := s.space(); err != nil {
			return v, err
		}
		b, _ = s.take()
		if b == '}' {
			break
		}
		if b != ',' {
			return v, fmt.Errorf("invalid JSON object separator")
		}
	}
	v.end = s.offset
	if kind == messageValue && role == "user" {
		// Role may follow content, so defer the last-user decision until here.
		s.lastUser = s.message
		if content != nil {
			s.lastUserContent = content
		}
	}
	if kind == messageValue || kind == contentPart {
		// Only explicit tool-result containers qualify. JSON strings and
		// lookalike objects in schemas or arbitrary outputs remain untouched.
		toolContainer := typ == "function_call_output" || typ == "custom_tool_call_output"
		if kind == contentPart {
			toolContainer = typ == "tool_result"
		}
		kept := s.images[:firstImage]
		for _, image := range s.images[firstImage:] {
			if image.tool && !toolContainer && !(kind == messageValue && role == "user") {
				continue
			}
			if kind == messageValue && role == "tool" {
				image.tool = true
			}
			kept = append(kept, image)
		}
		s.images = kept
	}
	// Direct message parts and typed tool output arrays share image decoding.
	// Tools definitions and serialized text results are never scanned as images.
	if (kind == contentPart || kind == toolOutputPart) && s.message >= 0 && (typ == "input_image" || typ == "image_url" || typ == "image") {
		span := direct
		if span == nil {
			span = nested
		}
		if span != nil || fileID || typ == "image" {
			// A text marker keeps image-only messages valid without retaining an
			// image slot. Latest-user image objects remain byte-for-byte intact.
			textType := "text"
			if typ == "input_image" {
				textType = "input_text"
			}
			s.images = append(s.images, imageSpan{start: v.start, end: v.end, message: s.message, value: `{"type":"` + textType + `","text":"[历史图片已移除]"}`, tool: kind == toolOutputPart})
		}
		if len(s.images) > 100000 {
			return v, fmt.Errorf("too many image slots")
		}
	}
	if kind == messageValue && s.onMessage != nil {
		// Only completed messages can establish a reliable user boundary.
		if err := s.onMessage(v, role); err != nil {
			return v, err
		}
	}
	return v, nil
}
