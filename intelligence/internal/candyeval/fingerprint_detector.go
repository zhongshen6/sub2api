package plugin

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"math"
	"os"
	"path/filepath"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

// The SDK and reference bank are pinned to the same Dubias commit. Scoring,
// parsing, challenge generation and request construction use its public API.
//
//go:embed data/lm-detector/shared_detector.bin
var detectorFile []byte

//go:embed data/lm-detector/models.json
var detectorModelsJSON []byte

//go:embed data/lm-detector/LICENSE
var detectorLicense string

var detectorRevision = fmt.Sprintf("sha256:%x", sha256.Sum256(detectorFile))

var fingerprintBank = mustDecode[struct {
	BuiltAt string `json:"built_at"`
	Models  []struct {
		ID string `json:"id"`
	} `json:"models"`
}](detectorModelsJSON)

// The official loader accepts a directory. Materialize the two embedded files
// once at startup, load their checked bank binding, then remove the directory.
// Live tests never read or write these files and never download new parameters.
var sharedDetector = func() *lmfpd.Detector {
	dir, err := os.MkdirTemp("", "sub2-dubias-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	for name, data := range map[string][]byte{"shared_detector.bin": detectorFile, "unified_bank.json": detectorModelsJSON} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			panic(err)
		}
	}
	detector, err := lmfpd.Load(context.Background(), lmfpd.LoadOptions{Sources: []string{dir}})
	if err != nil {
		panic(err)
	}
	return detector
}()

type fingerprintOutput = lmfpd.Output
type fingerprintAttribution = lmfpd.Analysis

func parseNumbers(text string) []int { return lmfpd.ParseNumbers(text) }

// Sampling rejects the same short replies as Dubias relaxed mode. The official
// analyzer remains authoritative for acceptance, sequence checks and ranking.
func minimumNumbers(expected int) int { return max(80, int(math.Ceil(float64(expected)*0.55))) }

func analyzeFingerprint(outputs []fingerprintOutput) (fingerprintAttribution, error) {
	analysis, err := sharedDetector.Analyze(outputs, false)
	if err != nil {
		return fingerprintAttribution{}, err
	}
	return *analysis, nil
}
