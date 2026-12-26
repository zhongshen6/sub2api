package main

import (
	"bytes"
	"io"
	"testing"
)

// Transferring a block must preserve its address and remove the old owner's
// right to recycle it, including when source cleanup happens before forwarding.
func TestTransferMovesOwnership(t *testing.T) {
	budget := &memoryBudget{limit: 5 * blockBytes}
	raw := &hybridStore{budget: budget, dir: t.TempDir()}
	out := &hybridStore{budget: budget, dir: t.TempDir()}
	data := bytes.Repeat([]byte("A"), 3*blockBytes+17)
	if _, err := raw.Write(data); err != nil {
		t.Fatal(err)
	}
	original := &raw.blocks[0].data[0]
	moved, copied, err := raw.transferTo(out, 3*blockBytes, make([]byte, blockBytes))
	if err != nil || copied != 0 || moved != 3*blockBytes || &out.blocks[0].data[0] != original {
		t.Fatal("whole blocks were not transferred directly")
	}
	raw.Close()
	if len(budget.free) != 1 {
		t.Fatal("source recycled a transferred block")
	}
	// Mutating all source-owned free blocks must not corrupt the destination.
	for _, block := range budget.free {
		for i := range block[:cap(block)] {
			block[:cap(block)][i] = 'Z'
		}
	}
	actual, err := io.ReadAll(io.NewSectionReader(out, 0, out.end))
	if err != nil || !bytes.Equal(actual, data[:3*blockBytes]) {
		t.Fatal("source cleanup corrupted transferred data")
	}
	out.Close()
	seen := make(map[*byte]bool)
	for _, block := range budget.free {
		pointer := &block[:1][0]
		if seen[pointer] {
			t.Fatal("a block was returned to the budget twice")
		}
		seen[pointer] = true
	}
	if len(seen) != 4 {
		t.Fatal("a transferred block leaked")
	}
}

// Exercise cut boundaries, gaps and partial tail blocks with both memory and
// file-backed stores. Readers must observe exactly the surviving byte ranges.
func TestTransferBoundariesAndSpills(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		sourceFile, targetFile bool
	}{
		{"memory", false, false}, {"source_file", true, false},
		{"target_file", false, true}, {"both_files", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			budget := &memoryBudget{limit: 16 * blockBytes}
			raw := &hybridStore{budget: budget, dir: t.TempDir()}
			out := &hybridStore{budget: budget, dir: t.TempDir()}
			defer raw.Close()
			defer out.Close()
			data := make([]byte, 5*blockBytes+17)
			for i := range data {
				data[i] = byte(i % 251)
			}
			if _, err := raw.Write(data); err != nil {
				t.Fatal(err)
			}
			if _, err := out.Write([]byte("prefix")); err != nil {
				t.Fatal(err)
			}
			if tc.sourceFile {
				if err := raw.spill(); err != nil {
					t.Fatal(err)
				}
			}
			if tc.targetFile {
				if err := out.spill(); err != nil {
					t.Fatal(err)
				}
			}
			raw.discardBefore(7)
			cut := int64(3*blockBytes + 13)
			buffer := make([]byte, blockBytes)
			if _, _, err := raw.transferTo(out, cut, buffer); err != nil {
				t.Fatal(err)
			}
			raw.discardBefore(cut + 64)
			if _, _, err := raw.transferTo(out, raw.end, buffer); err != nil {
				t.Fatal(err)
			}
			// Appending after a partial block transfer must reuse its capacity.
			if _, err := out.Write([]byte("suffix")); err != nil {
				t.Fatal(err)
			}
			want := append([]byte("prefix"), data[7:cut]...)
			want = append(want, data[cut+64:]...)
			want = append(want, []byte("suffix")...)
			actual, err := io.ReadAll(io.NewSectionReader(out, 0, out.end))
			if err != nil || !bytes.Equal(actual, want) {
				t.Fatal("transfer altered retained bytes")
			}
		})
	}
}
