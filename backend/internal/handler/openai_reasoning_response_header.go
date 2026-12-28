package handler

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const (
	openAIReasoningIncludedHeader = "x-reasoning-included"
	openAIReasoningWriterKey      = "openai_reasoning_response_writer"
)

// Keep this policy tied to the selected account, including cross-platform retries.
func setOpenAIReasoningResponsePolicy(c *gin.Context, platform string) {
	if c == nil || c.Writer == nil || c.Writer.Written() {
		return
	}
	var writer *openAIReasoningResponseWriter
	if value, ok := c.Get(openAIReasoningWriterKey); ok {
		writer, _ = value.(*openAIReasoningResponseWriter)
	}
	if writer != nil {
		// The next attempt gets its own upstream metadata, including same-platform retries.
		c.Writer.Header().Del(openAIReasoningIncludedHeader)
	}
	if writer == nil {
		if platform != service.PlatformOpenAI {
			return
		}
		writer = &openAIReasoningResponseWriter{ResponseWriter: c.Writer}
		c.Writer = writer
		c.Set(openAIReasoningWriterKey, writer)
	}
	writer.enabled = platform == service.PlatformOpenAI
}

type openAIReasoningResponseWriter struct {
	gin.ResponseWriter
	enabled bool
}

// Wait until commitment: upstream metadata, including an explicit false, wins.
func (w *openAIReasoningResponseWriter) apply() {
	if w.enabled && !w.Written() {
		if _, present := w.Header()[http.CanonicalHeaderKey(openAIReasoningIncludedHeader)]; !present {
			w.Header().Set(openAIReasoningIncludedHeader, "true")
		}
	}
}

func (w *openAIReasoningResponseWriter) WriteHeaderNow() {
	w.apply()
	w.ResponseWriter.WriteHeaderNow()
}

func (w *openAIReasoningResponseWriter) Write(body []byte) (int, error) {
	w.apply()
	return w.ResponseWriter.Write(body)
}

func (w *openAIReasoningResponseWriter) WriteString(body string) (int, error) {
	w.apply()
	return w.ResponseWriter.WriteString(body)
}

func (w *openAIReasoningResponseWriter) Flush() {
	w.apply()
	w.ResponseWriter.Flush()
}

// Preserve ResponseController traversal through the lightweight header wrapper.
func (w *openAIReasoningResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
