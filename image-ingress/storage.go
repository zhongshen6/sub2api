package main

import (
	"fmt"
	"io"
	"os"
	"sort"
)

const blockBytes = 32 * 1024

// One budget is shared by both the pending turn and the rewritten body.
// Recycle blocks inside the request to avoid allocation growth on long histories.
type memoryBudget struct {
	limit, allocated, peak int64
	free                   [][]byte
	diskBytes              int64
	spillFiles             int
}

func (b *memoryBudget) get() []byte {
	// Allocated includes the free list, so recycling cannot exceed the budget.
	if n := len(b.free); n > 0 {
		p := b.free[n-1]
		b.free = b.free[:n-1]
		return p[:0]
	}
	if b.allocated+blockBytes > b.limit {
		return nil
	}
	b.allocated += blockBytes
	b.peak = b.allocated
	return make([]byte, 0, blockBytes)
}

type dataBlock struct {
	start int64
	data  []byte
}

// Absolute offsets stay valid while committed prefixes are released.
// A spilled file is unlinked immediately and is never created on /tmp.
type hybridStore struct {
	budget     *memoryBudget
	dir        string
	blocks     []dataBlock
	start, end int64
	file       *os.File
	fileStart  int64
}

func (s *hybridStore) spill() error {
	f, err := os.CreateTemp(s.dir, ".request-*")
	if err != nil {
		return err
	}
	if err := os.Remove(f.Name()); err != nil {
		f.Close()
		return err
	}
	s.fileStart = s.start
	// A partly consumed first block must not reintroduce its discarded prefix.
	for _, block := range s.blocks {
		p := block.data
		if block.start < s.start {
			p = p[s.start-block.start:]
		}
		n, err := f.Write(p)
		s.budget.diskBytes += int64(n)
		if err != nil {
			f.Close()
			return err
		}
	}
	for _, block := range s.blocks {
		s.budget.free = append(s.budget.free, block.data[:0])
	}
	s.blocks = nil
	s.file = f
	s.budget.spillFiles++
	return nil
}

func (s *hybridStore) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		if s.file != nil {
			n, err := s.file.Write(p)
			s.end += int64(n)
			s.budget.diskBytes += int64(n)
			return written + n, err
		}
		if len(s.blocks) == 0 || len(s.blocks[len(s.blocks)-1].data) == blockBytes {
			block := s.budget.get()
			if block == nil {
				// Only the overflowing store spills; the other store stays in RAM.
				if err := s.spill(); err != nil {
					return written, err
				}
				continue
			}
			s.blocks = append(s.blocks, dataBlock{start: s.end, data: block})
		}
		last := &s.blocks[len(s.blocks)-1]
		n := min(len(p), blockBytes-len(last.data))
		last.data = append(last.data, p[:n]...)
		p = p[n:]
		written += n
		s.end += int64(n)
	}
	return written, nil
}

func (s *hybridStore) ReadAt(p []byte, off int64) (int, error) {
	// SectionReader can forward retained ranges without assembling a body copy.
	if off < s.start {
		return 0, fmt.Errorf("read before retained prefix")
	}
	if off >= s.end {
		return 0, io.EOF
	}
	if s.file != nil {
		return s.file.ReadAt(p, off-s.fileStart)
	}
	written := 0
	i := sort.Search(len(s.blocks), func(i int) bool {
		return s.blocks[i].start+int64(len(s.blocks[i].data)) > off
	})
	for ; i < len(s.blocks) && written < len(p); i++ {
		block := &s.blocks[i]
		n := copy(p[written:], block.data[off-block.start:])
		written += n
		off += int64(n)
	}
	if written < len(p) {
		return written, io.EOF
	}
	return written, nil
}

func (s *hybridStore) discardBefore(off int64) {
	// Preserve a partial boundary block, including any prefetched next message.
	s.start = off
	n := 0
	for n < len(s.blocks) && s.blocks[n].start+int64(len(s.blocks[n].data)) <= off {
		// Transferred blocks have a new owner and must not enter the free list.
		if s.blocks[n].data != nil {
			s.budget.free = append(s.budget.free, s.blocks[n].data[:0])
		}
		n++
	}
	clear(s.blocks[:n])
	s.blocks = s.blocks[n:]
}

// Consume retained bytes in order, transferring block ownership when both
// stores use the same RAM budget. Only cut blocks and disk data are copied.
func (s *hybridStore) transferTo(dst *hybridStore, end int64, scratch []byte) (moved, copied int64, err error) {
	if s == dst || end < s.start || end > s.end || len(scratch) == 0 {
		return 0, 0, fmt.Errorf("invalid block transfer range")
	}
	for s.start < end {
		off := s.start
		var p []byte
		if s.file == nil {
			if len(s.blocks) == 0 {
				return moved, copied, io.ErrUnexpectedEOF
			}
			block := &s.blocks[0]
			blockEnd := block.start + int64(len(block.data))
			if dst.file == nil && s.budget == dst.budget && block.start == off && blockEnd <= end {
				// Preserve the original full-capacity slice. A partially sliced
				// allocation could otherwise grow outside the shared RAM budget.
				dst.blocks = append(dst.blocks, dataBlock{start: dst.end, data: block.data})
				dst.end += int64(len(block.data))
				moved += int64(len(block.data))
				block.data = nil
				s.discardBefore(blockEnd)
				continue
			}
			next := min(end, blockEnd)
			p = block.data[off-block.start : next-block.start]
		} else {
			next := min(end-off, int64(len(scratch)))
			n, readErr := s.ReadAt(scratch[:next], off)
			if readErr != nil || int64(n) != next {
				if readErr == nil {
					readErr = io.ErrUnexpectedEOF
				}
				return moved, copied, readErr
			}
			p = scratch[:n]
		}
		n, writeErr := dst.Write(p)
		copied += int64(n)
		s.discardBefore(off + int64(n))
		if writeErr != nil {
			return moved, copied, writeErr
		}
		if n != len(p) {
			return moved, copied, io.ErrShortWrite
		}
	}
	return moved, copied, nil
}

func (s *hybridStore) Close() error {
	// Closing the last file descriptor deletes an unlinked spill immediately.
	for _, block := range s.blocks {
		s.budget.free = append(s.budget.free, block.data[:0])
	}
	s.blocks = nil
	if s.file != nil {
		err := s.file.Close()
		s.file = nil
		return err
	}
	return nil
}
