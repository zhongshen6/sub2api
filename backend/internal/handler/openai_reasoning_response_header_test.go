package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIReasoningResponseHeaderCommitment(t *testing.T) {
	for _, mode := range []string{"json", "sse", "write_string", "flush", "header_now"} {
		for _, upstream := range []string{"", "false", "true"} {
			t.Run(mode+"/"+upstream, func(t *testing.T) {
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				setOpsSelectedAccount(c, 1, service.PlatformOpenAI)
				// Simulate an upstream filter or delayed response replacing the header.
				c.Writer.Header().Del(openAIReasoningIncludedHeader)
				if upstream != "" {
					c.Writer.Header().Add(openAIReasoningIncludedHeader, upstream)
				}
				switch mode {
				case "json":
					c.JSON(http.StatusOK, gin.H{"ok": true})
				case "sse":
					c.Writer.Header().Set("Content-Type", "text/event-stream")
					_, err := c.Writer.Write([]byte("data: {}\n\n"))
					require.NoError(t, err)
					c.Writer.Flush()
				case "write_string":
					_, err := c.Writer.WriteString("ok")
					require.NoError(t, err)
				case "flush":
					c.Writer.Flush()
				case "header_now":
					c.Writer.WriteHeaderNow()
				}
				expected := upstream
				if expected == "" {
					expected = "true"
				}
				require.Equal(t, []string{expected}, recorder.Result().Header.Values(openAIReasoningIncludedHeader))
			})
		}
	}
}

func TestOpenAIReasoningResponseHeaderStagedStatus(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	setOpsSelectedAccount(c, 1, service.PlatformOpenAI)
	// Gin's WriteHeader stages a status; it must not install a fallback yet.
	c.Writer.WriteHeader(http.StatusOK)
	require.Empty(t, c.Writer.Header().Values(openAIReasoningIncludedHeader))
	c.Writer.Header().Add(openAIReasoningIncludedHeader, "false")
	c.Writer.WriteHeaderNow()
	require.Equal(t, []string{"false"}, recorder.Result().Header.Values(openAIReasoningIncludedHeader))
}

func TestOpenAIReasoningResponseHeaderPreservesEmptyUpstreamValue(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	setOpsSelectedAccount(c, 1, service.PlatformOpenAI)
	// Presence, rather than truthiness, decides whether to synthesize the header.
	c.Writer.Header().Set(openAIReasoningIncludedHeader, "")
	c.Writer.WriteHeaderNow()
	require.Equal(t, []string{""}, recorder.Result().Header.Values(openAIReasoningIncludedHeader))
}

func TestOpenAIReasoningResponseHeaderDiscardsPreviousAttempt(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	setOpsSelectedAccount(c, 1, service.PlatformOpenAI)
	c.Writer.Header().Set(openAIReasoningIncludedHeader, "previous-attempt")
	setOpsSelectedAccount(c, 2, service.PlatformOpenAI)
	c.Writer.WriteHeaderNow()
	require.Equal(t, []string{"true"}, recorder.Result().Header.Values(openAIReasoningIncludedHeader))
}

func TestOpenAIReasoningResponseHeaderAccountSwitch(t *testing.T) {
	for _, platforms := range [][]string{
		{service.PlatformOpenAI, service.PlatformAnthropic},
		{service.PlatformAnthropic},
		{service.PlatformGrok},
		{service.PlatformAnthropic, service.PlatformOpenAI},
	} {
		t.Run(platforms[0]+"/"+platforms[len(platforms)-1], func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			for i, platform := range platforms {
				setOpsSelectedAccount(c, int64(i+1), platform)
			}
			c.JSON(http.StatusOK, gin.H{"ok": true})
			expected := ""
			if platforms[len(platforms)-1] == service.PlatformOpenAI {
				expected = "true"
			}
			require.Equal(t, expected, recorder.Result().Header.Get(openAIReasoningIncludedHeader))
		})
	}
}

func TestOpenAIReasoningResponseHeaderPreservesOtherPlatformHeader(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	setOpsSelectedAccount(c, 1, service.PlatformOpenAI)
	setOpsSelectedAccount(c, 2, service.PlatformAnthropic)
	// A final non-OpenAI upstream remains responsible for its own response metadata.
	c.Writer.Header().Set(openAIReasoningIncludedHeader, "upstream-value")
	c.Writer.WriteHeaderNow()
	require.Equal(t, "upstream-value", recorder.Result().Header.Get(openAIReasoningIncludedHeader))
}

func TestOpenAIReasoningResponseHeaderWebSocketHandshake(t *testing.T) {
	// Check the real upgrade response and an unchanged frame through the wrapper.
	engine := gin.New()
	engine.GET("/ws", func(c *gin.Context) {
		setOpenAIReasoningResponsePolicy(c, service.PlatformOpenAI)
		conn, err := coderws.Accept(c.Writer, c.Request, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, payload, err := conn.Read(c.Request.Context())
		if err == nil {
			_ = conn.Write(c.Request.Context(), coderws.MessageText, payload)
		}
	})
	server := httptest.NewServer(engine)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, response, err := coderws.Dial(ctx, server.URL+"/ws", nil)
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	require.Equal(t, "true", response.Header.Get(openAIReasoningIncludedHeader))
	require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte("unchanged")))
	_, payload, err := conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "unchanged", string(payload))
}
