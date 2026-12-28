package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
)

// NativeCredential exposes only display/scheduling metadata. Provider secrets
// remain owned by Sub2API and never enter this library or its original UI.
type NativeCredential = credential

type NativeResponse struct {
	Body       []byte
	StatusCode int
}

type NativeExecutor func(context.Context, string, string, []byte, http.Header) (NativeResponse, error)

var nativeCredentials func() ([]NativeCredential, error)
var nativeExecutor NativeExecutor

// modelDispatch remains replaceable by the original behavioral tests. The
// production path calls the independent service's authenticated Sub2API adapter.
var modelDispatch = executeNativeModel

func executeModel(ctx context.Context, auth credential, model string, body any, headers http.Header) (modelResponse, error) {
	// Official fingerprint builders also enter here; preserve their prompt and options.
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(body); err != nil {
		return modelResponse{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded.Bytes(), &fields); err != nil || fields == nil {
		return modelResponse{}, fmt.Errorf("invalid diagnostic request")
	}
	var instructions string
	_ = json.Unmarshal(fields["instructions"], &instructions)
	if next := testInstructions(instructions); next != instructions {
		fields["instructions"], _ = json.Marshal(next)
		body = fields
	}
	return modelDispatch(ctx, auth, model, body, headers)
}

func InitializeNative(stateFile string, list func() ([]NativeCredential, error), execute NativeExecutor) error {
	if err := os.MkdirAll(filepath.Dir(stateFile), 0o750); err != nil {
		return err
	}
	statePath = stateFile
	nativeCredentials, nativeExecutor = list, execute
	loadState()
	return stateLoadError
}

// NativeUI returns the immutable embedded document without a per-request copy.
func NativeUI() []byte { return uiHTML }

// DispatchNative preserves the original management contract without installing
// a plugin, registering an executor, or accepting arbitrary forwarding targets.
func DispatchNative(method, path string, query url.Values, body []byte) (int, []byte) {
	result := handleManagement(managementRequest{Method: method, Path: path, Query: query, Body: body})
	return result.StatusCode, result.Body
}

func executeNativeModel(ctx context.Context, auth credential, model string, body any, headers http.Header) (result modelResponse, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("native model forwarding failed: %v", recovered)
		}
	}()
	if nativeExecutor == nil {
		return modelResponse{}, fmt.Errorf("native account forwarding is unavailable")
	}
	var request bytes.Buffer
	encoder := json.NewEncoder(&request)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(body); err != nil {
		return modelResponse{}, err
	}
	response, err := nativeExecutor(ctx, auth.ID, model, bytes.TrimSpace(request.Bytes()), headers.Clone())
	// HTTP failures are failures even when a transport forgets to set err.
	if err == nil && (response.StatusCode < 200 || response.StatusCode >= 300) {
		err = fmt.Errorf("HTTP %d: %s", response.StatusCode, truncate(string(response.Body), 500))
	}
	if err != nil {
		err = audioRequestError{status: response.StatusCode, cause: err}
		if response.StatusCode == http.StatusRequestTimeout || response.StatusCode >= 500 {
			err = retryableError{err}
		}
		return modelResponse{}, err
	}
	var out responseBody
	if json.Valid(response.Body) {
		if err := json.Unmarshal(response.Body, &out); err != nil {
			return modelResponse{}, err
		}
	} else {
		var err error
		out, err = parseResponseEvents(response.Body)
		if err != nil {
			return modelResponse{}, retryableError{err}
		}
	}
	result, err = answerOf(out)
	if err != nil {
		err = retryableError{err}
	}
	return result, err
}
