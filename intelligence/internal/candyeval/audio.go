package plugin

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// The expected answer exists only in server-side grading, never in the prompt.
const audioPrompt = "Transcribe the attached audio verbatim. Reply only with the words you hear. Do not guess if you cannot hear it."

//go:embed data/audio_probe.wav
var audioProbeWAV []byte

type inputAudio struct {
	Data   string `json:"data"`
	Format string `json:"format"`
}

var audioData = base64.StdEncoding.EncodeToString(audioProbeWAV)
var audioNumber = regexp.MustCompile(`\b(?:42|forty[ -]?two)\b`)

// Use the same record/table contract as the other text-answer checks.
func audioRunResponse(body []byte) managementResponse {
	var req candyRunRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return jsonError(http.StatusBadRequest, "请求格式错误")
	}
	req.Model, req.Effort = strings.TrimSpace(req.Model), strings.TrimSpace(req.Effort)
	if !validModelName(req.Model, true) {
		return jsonError(http.StatusBadRequest, "请选择模型")
	}
	req.Runs = min(max(req.Runs, 1), candyMaxRuns)
	return startRuns("audio", req.runRequest, req.Runs,
		func(id string) {
			records.Audios.add(id, candyRecord{record: skippedRecord(req.Model), Effort: req.Effort})
		},
		func(ctx context.Context, auth credential, p *progress) {
			for range req.Runs {
				r := evaluateAudio(ctx, auth, req.Model, req.Effort)
				if ctx.Err() != nil {
					return
				}
				mu.Lock()
				records.Audios.add(auth.ID, r)
				p.Done++
				_ = saveStateLocked()
				mu.Unlock()
			}
		})
}

func audioRecognized(answer string) bool {
	answer = strings.ToLower(answer)
	return strings.Contains(answer, "lantern") && audioNumber.MatchString(answer)
}

func evaluateAudio(ctx context.Context, auth credential, model, effort string) candyRecord {
	started := time.Now()
	r := candyRecord{record: newRecord(model, started), Effort: effort, Attempts: 1}
	if effort == "none" {
		effort = ""
	}
	body, headers := codexTurn(auth.ID, model, effort, "", audioPrompt)
	body.Input[0].Content = append(body.Input[0].Content, codexContent{
		Type: "input_audio", InputAudio: &inputAudio{Data: audioData, Format: "wav"},
	})
	// A capability probe is one attempt: HTTP/SSE failures must not turn into a
	// passing result through a retry, a different account or a different model.
	requestCtx, cancel := context.WithTimeout(ctx, challengeTimeout)
	defer cancel()
	out, err := executeModel(requestCtx, auth, model, body, headers)
	r.DurationMS, r.usage, r.Answer = time.Since(started).Milliseconds(), out.usage, out.Answer
	switch {
	case err != nil:
		r.Status, r.Error = "failed", truncate(err.Error(), 500)
		r.AudioUnsupported = explicitAudioUnsupported(err)
	case audioRecognized(out.Answer):
		r.Status = "correct"
	default:
		r.Status = "wrong"
	}
	return r
}

type audioRequestError struct {
	status int
	cause  error
}

func (e audioRequestError) Error() string { return e.cause.Error() }
func (e audioRequestError) Unwrap() error { return e.cause }

// A malformed probe, a rate limit or an outage must never disable an account.
func explicitAudioUnsupported(err error) bool {
	var response audioRequestError
	if !errors.As(err, &response) || (response.status != 400 && response.status != 422) {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "audio") && (strings.Contains(message, "does not support") ||
		strings.Contains(message, "not supported") || strings.Contains(message, "unsupported audio") ||
		strings.Contains(message, "audio is unsupported"))
}

// RunAutomaticAudio shares manual-test exclusion, grading, history and shutdown.
func RunAutomaticAudio(ctx context.Context, account NativeCredential, model string) (AudioCheckResult, error) {
	mu.Lock()
	if running[account.ID] != nil || runCtx.Err() != nil {
		mu.Unlock()
		return AudioCheckResult{}, fmt.Errorf("account is busy or checks are stopping")
	}
	child, cancel := context.WithCancel(ctx)
	p := &progress{Test: "audio", Model: model, Total: 1, cancel: cancel}
	running[account.ID] = p
	tasks.Add(1)
	mu.Unlock()
	defer tasks.Done()
	defer cancel()
	defer func() { mu.Lock(); delete(running, account.ID); mu.Unlock() }()
	r := evaluateAudio(child, account, model, "low")
	if child.Err() != nil {
		return AudioCheckResult{}, child.Err()
	}
	r.Automatic = true
	mu.Lock()
	records.Audios.add(account.ID, r)
	p.Done = 1
	err := saveStateLocked()
	mu.Unlock()
	// A grading result must be durable before automation changes scheduling.
	if err != nil {
		return AudioCheckResult{}, err
	}
	return AudioCheckResult{RecordID: r.ID, Status: r.Status, Error: r.Error,
		Answer: r.Answer, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
		DefiniteFailure: r.Status == "wrong" || r.AudioUnsupported}, nil
}

type AudioCheckResult struct {
	RecordID        string `json:"record_id"`
	Status          string `json:"status"`
	Error           string `json:"error,omitempty"`
	Answer          string `json:"answer,omitempty"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	DefiniteFailure bool   `json:"definite_failure"`
}
