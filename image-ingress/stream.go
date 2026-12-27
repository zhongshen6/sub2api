package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
)

const currentToolImageLimit = 3
const imagePolicy = "history_images_to_text_except_last_user_and_latest_3_tool_images"

type streamReport struct {
	imageReport
	memoryPeak, diskBytes, movedBytes, copiedBytes int64
	spillFiles                                     int
	archiveName                                    string
	archiveErr                                     error
	promptAppended                                 bool
	promptBytes                                    int64
}

// Keep the original source error even if the JSON scanner sees a truncated
// token first, so transport and decoder failures retain their actual cause.
type observedReader struct {
	reader io.Reader
	bytes  int64
	err    error
}

func (r *observedReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.bytes += int64(n)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

// Output is synchronous: downstream backpressure stops parsing and decoding.
// The final segment is withheld until JSON and the decoder's checksum validate.
func transform(source io.Reader, destination io.Writer, dir string, memoryLimit int64, archive *bodyArchive) (report streamReport, err error) {
	return transformWithPrompt(source, destination, dir, memoryLimit, archive, "", "")
}

func transformWithPrompt(source io.Reader, destination io.Writer, dir string, memoryLimit int64, archive *bodyArchive, path, prompt string) (report streamReport, err error) {
	budget := &memoryBudget{limit: memoryLimit}
	raw := &hybridStore{budget: budget, dir: dir}
	defer raw.Close()
	recorder := newRecording(archive, budget, dir)
	defer recorder.abort()
	input := &observedReader{reader: source}
	s := &imageScanner{r: bufio.NewReaderSize(io.TeeReader(input, raw), 64*1024), message: -1, lastUser: -1}
	scratch := make([]byte, blockBytes)
	defer func() {
		report.before = input.bytes
		report.memoryPeak = budget.peak
		report.diskBytes = budget.diskBytes
		report.spillFiles = budget.spillFiles
		if recorder != nil {
			report.archiveName, report.archiveErr = recorder.name, recorder.err
		}
		if err != nil && input.err != nil {
			err = input.err
		}
	}()
	write := func(p []byte) error {
		n, e := destination.Write(p)
		report.after += int64(n)
		if e == nil && n != len(p) {
			e = io.ErrShortWrite
		}
		if e == nil && recorder != nil {
			recorder.write(p, scratch)
		}
		return e
	}
	retain := func(start, end int64) error {
		if start < raw.start || end < start || end > raw.end {
			return fmt.Errorf("invalid retained range")
		}
		raw.discardBefore(start)
		for raw.start < end {
			off := raw.start
			var p []byte
			if raw.file == nil {
				block := &raw.blocks[0]
				next := min(end, block.start+int64(len(block.data)))
				p = block.data[off-block.start : next-block.start]
			} else {
				next := min(end-off, int64(len(scratch)))
				n, e := raw.ReadAt(scratch[:next], off)
				if e != nil {
					return e
				}
				p = scratch[:n]
			}
			// Pipe.Write returns only after the transport has consumed this chunk.
			n, e := destination.Write(p)
			report.after += int64(n)
			if e != nil {
				return e
			}
			if n != len(p) {
				return io.ErrShortWrite
			}
			if recorder != nil {
				moved, copied := recorder.consume(raw, off+int64(n), p, scratch)
				report.movedBytes += moved
				report.copiedBytes += copied
			} else {
				raw.discardBefore(off + int64(n))
			}
		}
		return nil
	}
	commit := func(boundary int64, final bool) error {
		cursor := raw.start
		toolImageCutoff := boundary
		if final {
			// Resolve the last three across the entire current tool sequence.
			// Last-user attachments do not consume this tool-image allowance.
			kept := 0
			for i := len(s.images) - 1; i >= 0; i-- {
				span := s.images[i]
				if span.end <= boundary && span.tool && (s.lastUser < 0 || span.message >= s.lastUser) {
					toolImageCutoff = span.start
					kept++
					if kept == currentToolImageLimit {
						break
					}
				}
			}
		}
		insertion, shouldInsert := promptInsertionFor(s, path, prompt)
		inserted := false
		writePrompt := func() error {
			if !shouldInsert || inserted {
				return nil
			}
			if err := retain(cursor, insertion.offset); err != nil {
				return err
			}
			if err := write([]byte(insertion.value)); err != nil {
				return err
			}
			cursor = insertion.offset
			inserted = true
			report.promptAppended = true
			report.promptBytes += int64(len(insertion.value))
			return nil
		}
		remaining := s.images[:0]
		for _, span := range s.images {
			if span.end > boundary {
				remaining = append(remaining, span)
				continue
			}
			if final && shouldInsert && insertion.offset >= cursor && insertion.offset <= span.start {
				if err := writePrompt(); err != nil {
					return err
				}
			}
			if final && ((!span.tool && span.message == s.lastUser) ||
				(span.tool && (s.lastUser < 0 || span.message >= s.lastUser) && span.start >= toolImageCutoff)) {
				continue
			}
			if e := retain(cursor, span.start); e != nil {
				return e
			}
			raw.discardBefore(span.end)
			if e := write([]byte(span.value)); e != nil {
				return e
			}
			report.replaced++
			cursor = span.end
		}
		if final && shouldInsert && insertion.offset >= cursor && insertion.offset <= boundary {
			if err := writePrompt(); err != nil {
				return err
			}
		}
		if e := retain(cursor, boundary); e != nil {
			return e
		}
		s.images = remaining
		return nil
	}
	s.onMessage = func(v jsonValue, role string) error {
		if role == "user" {
			return commit(v.start, false)
		}
		return nil
	}
	_, err = s.value(0, rootValue)
	if err == nil {
		if e := s.space(); !errors.Is(e, io.EOF) {
			if e == nil {
				e = fmt.Errorf("trailing JSON data")
			}
			err = e
		}
	}
	if err != nil {
		// A parser EOF means truncation, not a successful outgoing request EOF.
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return report, err
	}
	if err = commit(s.offset, true); err != nil {
		return report, err
	}
	report.before = input.bytes
	// A complete archive can be published only after decoder EOF was verified.
	recorder.finish(report.imageReport)
	return report, nil
}
