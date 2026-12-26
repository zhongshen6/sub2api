package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
)

// Verify every byte value at every alignment, including non-ASCII bytes and
// word boundaries. Borrow-based candidates must never skip a special byte.
func TestWordScanEveryByteAndAlignment(t *testing.T) {
	for size := 1; size <= 40; size++ {
		for pos := 0; pos < size; pos++ {
			for value := 0; value < 256; value++ {
				p := bytes.Repeat([]byte{'a'}, size)
				p[pos] = byte(value)
				want := len(p)
				if value == '"' || value == '\\' || value < 0x20 {
					want = pos
				}
				if got := plainStringPrefix(p); got != want {
					t.Fatalf("size=%d pos=%d byte=%d got=%d want=%d", size, pos, value, got, want)
				}
			}
		}
	}
}

// Mixed bytes exercise borrows across adjacent lanes independently of JSON.
func TestWordScanAgainstScalar(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 10000; i++ {
		p := make([]byte, rng.Intn(1024))
		rng.Read(p)
		want := len(p)
		for j, value := range p {
			if value == '"' || value == '\\' || value < 0x20 {
				want = j
				break
			}
		}
		if got := plainStringPrefix(p); got != want {
			t.Fatalf("case=%d got=%d want=%d", i, got, want)
		}
	}
}

// A separate decoder verifies string validity; the trailing marker detects
// consuming beyond the token. Large strings still retain only their offsets.
func checkFastQuoted(t *testing.T, token string, size int) {
	t.Helper()
	var expected string
	valid := json.Unmarshal([]byte(token), &expected) == nil
	s := &imageScanner{r: bufio.NewReaderSize(strings.NewReader(token+","), size)}
	v, err := s.quoted()
	if (err == nil) != valid {
		t.Fatalf("validation differs: size=%d length=%d valid=%t err=%v", size, len(token), valid, err)
	}
	if !valid {
		return
	}
	if s.offset != int64(len(token)) || v.end != s.offset {
		t.Fatalf("incorrect end: offset=%d want=%d", s.offset, len(token))
	}
	if next, _ := s.r.ReadByte(); next != ',' {
		t.Fatal("scanner consumed trailing marker")
	}
	if len(token) <= 256 && v.text != expected {
		t.Fatal("short label decoding changed")
	}
}

func TestChunkedStringBoundaries(t *testing.T) {
	for _, length := range []int{0, 1, 252, 253, 254, 255, 256, 257, 4094, 4095, 4096, 65534, 65535, 65536, 131072} {
		prefix := `"` + strings.Repeat("a", length)
		for _, tail := range []string{`"`, `\"x"`, `\\x"`, `\u0041x"`, `\uD83D\uDE00"`, `\n"`, `\x"`, `\u00z1"`, "\x00\"", "\n\"", `\`, ""} {
			for _, size := range []int{16, 63, 4096, 65536} {
				checkFastQuoted(t, prefix+tail, size)
			}
		}
	}
}

// Fuzz the optimized string path while keeping fixture contents out of tests.
func FuzzChunkedString(f *testing.F) {
	f.Add("label", uint16(16))
	f.Add(strings.Repeat("a", 65536)+"\\\"\n", uint16(4096))
	f.Add("中文😀", uint16(63))
	f.Fuzz(func(t *testing.T, text string, size uint16) {
		if len(text) > 1<<20 {
			t.Skip()
		}
		token, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		checkFastQuoted(t, string(token), 16+int(size))
	})
}
