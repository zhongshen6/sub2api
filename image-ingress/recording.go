package main

import (
	"fmt"
	"io"
	"os"
)

// Until the final output crosses the diagnostic threshold, retain its prefix
// in the same body-block budget as the pending input. Whole blocks are adopted.
// An optional diagnostic failure must never reject a valid inference request.
type recording struct {
	archive *bodyArchive
	prefix  *hybridStore
	file    *os.File
	size    int64
	err     error
	name    string
}

func newRecording(a *bodyArchive, budget *memoryBudget, dir string) *recording {
	if a == nil {
		return nil
	}
	return &recording{archive: a, prefix: &hybridStore{budget: budget, dir: dir}}
}

func (r *recording) fail(err error) {
	if r.err == nil {
		r.err = err
	}
	r.abort()
}

func (r *recording) abort() {
	if r == nil {
		return
	}
	if r.prefix != nil {
		r.prefix.Close()
		r.prefix = nil
	}
	if r.file != nil {
		r.archive.abort(r.file)
		r.file = nil
	}
}

func (r *recording) admit(n int64, scratch []byte) bool {
	if r == nil || r.err != nil {
		return false
	}
	if r.file == nil && r.size+n > r.archive.threshold {
		f, err := r.archive.begin()
		if err != nil {
			r.fail(err)
			return false
		}
		r.file = f
		// This is the only complete prefix copy to the diagnostic file.
		// The incoming chunk may itself use scratch; flushing must not overwrite it.
		_, err = io.CopyBuffer(f, io.NewSectionReader(r.prefix, 0, r.prefix.end), make([]byte, blockBytes))
		if err != nil {
			r.fail(err)
			return false
		}
		r.prefix.Close()
		r.prefix = nil
	}
	return true
}

func (r *recording) write(p, scratch []byte) {
	if !r.admit(int64(len(p)), scratch) {
		return
	}
	var err error
	if r.file != nil {
		_, err = r.file.Write(p)
	} else {
		_, err = r.prefix.Write(p)
	}
	if err != nil {
		r.fail(err)
		return
	}
	r.size += int64(len(p))
}

func (r *recording) consume(raw *hybridStore, end int64, p, scratch []byte) (moved, copied int64) {
	if !r.admit(int64(len(p)), scratch) {
		raw.discardBefore(end)
		return 0, 0
	}
	if r.file != nil {
		r.write(p, scratch)
		raw.discardBefore(end)
		return 0, int64(len(p))
	}
	// The network pipe has consumed p synchronously, so the archive prefix
	// can safely take ownership while input processing continues.
	moved, copied, err := raw.transferTo(r.prefix, end, scratch)
	if err != nil {
		r.fail(err)
		raw.discardBefore(end)
		return moved, copied
	}
	r.size += int64(len(p))
	return moved, copied
}

func (r *recording) finish(report imageReport) {
	if r == nil || r.err != nil {
		return
	}
	if r.size != report.after {
		r.fail(fmt.Errorf("recorded output size mismatch"))
		return
	}
	if r.file != nil {
		f := r.file
		r.file = nil
		r.name, r.err = r.archive.publish(f, report)
	}
	if r.prefix != nil {
		r.prefix.Close()
		r.prefix = nil
	}
}
