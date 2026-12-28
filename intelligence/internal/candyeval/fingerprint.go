package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

// Each run sends fingerprintTarget challenges, at most that many at once per credential and
// fingerprintGlobalConcurrency across credentials. Each challenge holds its slot for one request.
const (
	fingerprintTarget            = 3
	fingerprintGlobalConcurrency = 6
	fingerprintMaxText           = 64000
)

type fingerprintChallenge struct {
	Instructions  string `json:"instructions,omitempty"`
	Prompt        string `json:"prompt"`
	ExpectedCount int    `json:"expected_count"`
}

func fingerprintChallenges() []fingerprintChallenge {
	generated, err := lmfpd.GenerateChallenges(fingerprintTarget)
	if err != nil {
		panic(err)
	}
	challenges := make([]fingerprintChallenge, len(generated))
	for i, c := range generated {
		challenges[i] = fingerprintChallenge{Prompt: c.Prompt, ExpectedCount: c.ExpectedCount}
	}
	return challenges
}

// fingerprintAliases maps tested models to the candidate that stands for them: the bank enrolls gpt-6.1-sol
// answers under gpt-6-astra, and deepseek-flash serves the model enrolled as deepseek-v4.1-flash-1214.
// The page compares models with the same table.
var fingerprintAliases = map[string]string{"gpt-6.1-sol": "gpt-6-astra", "deepseek-flash": "deepseek-v4.1-flash-1214"}

// fingerprintModelID is the candidate a model name stands for, without a provider prefix such as "openai/".
func fingerprintModelID(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	model = model[strings.LastIndex(model, "/")+1:]
	if alias, ok := fingerprintAliases[model]; ok {
		return alias
	}
	return model
}

type fingerprintSample struct {
	fingerprintChallenge
	Attempts int    `json:"attempts,omitempty"`
	Text     string `json:"text,omitempty"`
	Error    string `json:"error,omitempty"`
	Parsed   int    `json:"parsed_numbers"`
	Valid    bool   `json:"accepted"`
}

// fingerprintRecord is one run of challenges: its status is completed, partial (only some answers valid),
// failed, cancelled or skipped.
type fingerprintRecord struct {
	record
	DetectorRevision string                  `json:"detector_revision"`
	Concurrency      int                     `json:"concurrency,omitempty"`
	Samples          []fingerprintSample     `json:"samples"`
	Attribution      *fingerprintAttribution `json:"attribution,omitempty"`
	ModelMatch       *bool                   `json:"model_match,omitempty"`
}

// Save the comparison with the run. Historical aliases belong to their bank,
// so updating a rolling model name cannot silently relabel previous results.
func (r *fingerprintRecord) compareModel() {
	if r.ModelMatch != nil || r.Attribution == nil || r.Attribution.Prediction == "" {
		return
	}
	normalize := fingerprintModelID
	if r.DetectorRevision == "sha256:9ac93e5e580f5bac887f97a20bfae15d0a3ad08c6372e4b3552fce6708078a80" {
		normalize = func(model string) string {
			id := strings.ToLower(strings.TrimSpace(model))
			id = id[strings.LastIndex(id, "/")+1:]
			if id == "deepseek-flash" {
				return "deepseek-v4.1-flash-1017"
			}
			return fingerprintModelID(model)
		}
	}
	matched := normalize(r.Model) == normalize(r.Attribution.Prediction)
	r.ModelMatch = &matched
}

// summary drops the samples and rankings that only the detail dialog shows.
func (r fingerprintRecord) summary() fingerprintRecord {
	r.Samples = nil
	if r.Attribution != nil {
		attribution := *r.Attribution
		attribution.Results, attribution.Diagnostics = nil, nil
		r.Attribution = &attribution
	}
	return r
}

type fingerprintRunRequest struct {
	runRequest
	Concurrency    int    `json:"concurrency"`
	PromptMode     string `json:"prompt_mode"`
	InjectedPrompt string `json:"injected_prompt"`
}

var fingerprintSlots = make(chan struct{}, fingerprintGlobalConcurrency)

func fingerprintRunResponse(body []byte) managementResponse {
	var req fingerprintRunRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return jsonError(http.StatusBadRequest, "请求格式错误")
	}
	req.Model = strings.TrimSpace(req.Model)
	if !validModelName(req.Model, false) {
		return jsonError(http.StatusBadRequest, "请选择不含推理强度后缀的模型")
	}
	if req.Concurrency == 0 {
		req.Concurrency = fingerprintTarget
	}
	if req.Concurrency < 1 || req.Concurrency > fingerprintTarget {
		return jsonError(http.StatusBadRequest, fmt.Sprintf("每凭证并发须为 1–%d", fingerprintTarget))
	}
	if req.PromptMode == "" {
		req.PromptMode = "original"
	}
	if !validFingerprintPromptMode(req.PromptMode) || len(req.InjectedPrompt) > fingerprintPromptMaxBytes {
		return jsonError(http.StatusBadRequest, "题面或附加提示词无效")
	}
	return startRuns("fingerprint", req.runRequest, fingerprintTarget,
		func(id string) {
			records.Fingerprints.add(id, fingerprintRecord{record: skippedRecord(req.Model), DetectorRevision: detectorRevision})
		},
		func(ctx context.Context, auth credential, p *progress) { runFingerprint(ctx, auth, req, p) })
}

func runFingerprint(ctx context.Context, auth credential, req fingerprintRunRequest, p *progress) {
	started := time.Now()
	done := 0
	r := fingerprintRecord{record: newRecord(req.Model, started), DetectorRevision: detectorRevision, Concurrency: req.Concurrency}
	r.Status = "completed"
	defer func() {
		if ctx.Err() != nil {
			r.Status = "cancelled"
		}
		if recovered := recover(); recovered != nil {
			r.Status, r.Error = "failed", fmt.Sprint(recovered)
		}
		r.DurationMS = time.Since(started).Milliseconds()
		r.compareModel()
		mu.Lock()
		defer mu.Unlock()
		records.Fingerprints.add(auth.ID, r)
		_ = saveStateLocked()
	}()
	challenges := configuredFingerprintChallenges(req.PromptMode, req.InjectedPrompt)
	type event struct {
		index  int
		sample fingerprintSample
		output modelResponse
		err    error
	}
	jobs, events := make(chan int, fingerprintTarget), make(chan event, fingerprintTarget)
	for i := range challenges {
		jobs <- i
	}
	close(jobs)
	var workers sync.WaitGroup
	for range req.Concurrency {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				select {
				case fingerprintSlots <- struct{}{}:
				case <-ctx.Done():
					return
				}
				sample, output, err := collectFingerprintSample(ctx, auth, req.Model, challenges[i])
				<-fingerprintSlots
				if sample.Attempts > 0 {
					events <- event{i, sample, output, err}
				}
			}
		}()
	}
	go func() { workers.Wait(); close(events) }()
	samples := make([]*fingerprintSample, fingerprintTarget)
	for e := range events {
		samples[e.index] = &e.sample
		r.add(e.output.usage)
		if !errors.Is(e.err, context.Canceled) {
			done++
		}
		mu.Lock()
		p.Done = done
		mu.Unlock()
	}
	var outputs []fingerprintOutput
	// Preserve challenge order even when requests complete out of order.
	for _, sample := range samples {
		if sample == nil {
			continue
		}
		r.Samples = append(r.Samples, *sample)
		outputs = append(outputs, fingerprintOutput{Text: sample.Text, ExpectedCount: sample.ExpectedCount})
	}
	if ctx.Err() != nil {
		r.Status = "cancelled"
		return
	}
	attr, err := analyzeFingerprint(outputs)
	switch {
	case err == nil && attr.UsedOutputs > 0:
		r.Attribution = &attr
		if attr.UsedOutputs < fingerprintTarget {
			r.Status = "partial"
		}
	case len(r.Samples) > 0 && r.Samples[len(r.Samples)-1].Error != "":
		// No answer was valid; the last request's error tells why.
		r.Status, r.Error = "failed", r.Samples[len(r.Samples)-1].Error
	default:
		r.Status, r.Error = "failed", "未采集到有效数字序列"
		if err != nil {
			r.Error = err.Error()
		}
	}
}

// Each Dubias challenge is sent once. A failed or short reply stays failed and
// the remaining valid replies may produce a partial ranking, without retries.
func collectFingerprintSample(ctx context.Context, auth credential, model string, challenge fingerprintChallenge) (sample fingerprintSample, out modelResponse, err error) {
	sample.fingerprintChallenge = challenge
	if err = ctx.Err(); err != nil {
		return
	}
	request, buildErr := lmfpd.BuildRequest(lmfpd.DetectConfig{BaseURL: "https://diagnostic.invalid/v1", APIKey: "transport-owned", Model: model, API: lmfpd.APIResponses}, challenge.Prompt)
	if buildErr != nil {
		err = buildErr
		return
	}
	sample.Attempts = 1
	requestCtx, cancel := context.WithTimeout(ctx, challengeTimeout)
	defer cancel()
	// Retain only the transport identity required by Codex accounts. The body
	// comes from Dubias; the common executor only adds the short test instruction.
	out, err = executeModel(requestCtx, auth, model, request.Body, codexHeaders())
	if err == nil {
		sample.Text, sample.Parsed, err = fingerprintText(out.Answer, challenge.ExpectedCount)
	}
	sample.Valid = err == nil
	if err != nil {
		sample.Error = truncate(err.Error(), 500)
	}
	return
}

// fingerprintText returns the text of answer that the detector scores and the count of its numbers, or why
// the answer cannot be scored. Like the upstream detector, only the requested count is scored when an answer runs
// longer.
func fingerprintText(answer string, expected int) (text string, parsed int, err error) {
	if len(answer) > fingerprintMaxText {
		return "", 0, errors.New("回答过长")
	}
	text, numbers := answer, parseNumbers(answer)
	if len(numbers) > expected {
		numbers = numbers[:expected]
		values := make([]string, len(numbers))
		for i, n := range numbers {
			values[i] = strconv.Itoa(n)
		}
		text = strings.Join(values, ", ")
	}
	if len(numbers) < minimumNumbers(expected) {
		err = errors.New("有效数字不足")
	}
	return text, len(numbers), err
}
