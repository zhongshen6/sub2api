package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const cialloPrompt = "ciallo"

// Match the complete face, permitting only the same wave, space and star variants
// as the Sub2API adaptation. A greeting or a star alone is never a match.
var cialloFace = regexp.MustCompile(`[～〜~∼〰][\s\x{00a0}\x{3000}]*\([\s\x{00a0}\x{3000}]*∠[\s\x{00a0}\x{3000}]*・[\s\x{00a0}\x{3000}]*ω[\s\x{00a0}\x{3000}]*<[\s\x{00a0}\x{3000}]*\)[\s\x{00a0}\x{3000}]*⌒[\s\x{00a0}\x{3000}]*[★☆]`)

// Ciallo uses the existing text-result layout without sharing candy history.
func cialloRunResponse(body []byte) managementResponse {
	var req candyRunRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return jsonError(http.StatusBadRequest, "请求格式错误")
	}
	req.Model, req.Effort = strings.TrimSpace(req.Model), strings.TrimSpace(req.Effort)
	if !validModelName(req.Model, true) {
		return jsonError(http.StatusBadRequest, "请选择模型")
	}
	req.Runs = min(max(req.Runs, 1), candyMaxRuns)
	return startRuns("ciallo", req.runRequest, req.Runs,
		func(id string) {
			records.Ciallos.add(id, candyRecord{record: skippedRecord(req.Model), Effort: req.Effort})
		},
		func(ctx context.Context, auth credential, p *progress) {
			for range req.Runs {
				r := evaluateCiallo(ctx, auth, req.Model, req.Effort)
				if ctx.Err() != nil {
					return
				}
				mu.Lock()
				records.Ciallos.add(auth.ID, r)
				p.Done++
				_ = saveStateLocked()
				mu.Unlock()
			}
		})
}

func evaluateCiallo(ctx context.Context, auth credential, model, effort string) candyRecord {
	started := time.Now()
	r := candyRecord{record: newRecord(model, started), Effort: effort}
	out, attempts, err := askCodex(ctx, auth, model, effort, "", cialloPrompt, answerTimeout, nil)
	r.DurationMS, r.Attempts, r.usage = time.Since(started).Milliseconds(), attempts, out.usage
	// Keep the complete reply, including failed responses with partial text.
	r.Answer = out.Answer
	switch {
	case err != nil:
		r.Status, r.Error = "failed", truncate(err.Error(), 500)
	case cialloFace.MatchString(out.Answer):
		r.Status = "correct"
	default:
		r.Status = "wrong"
	}
	return r
}
