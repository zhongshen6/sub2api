package admin

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Every diagnostic capability requires full administrator access, including
// inventory reads. The independent application never receives provider secrets.
func allowIntelligence(c *gin.Context) bool {
	if adminaccess.RestrictedFromContext(c.Request.Context()) != nil {
		response.Error(c, http.StatusForbidden, "Full administrator access is required")
		return false
	}
	return true
}

func (h *AccountHandler) IntelligenceAccounts(c *gin.Context) {
	if !allowIntelligence(c) {
		return
	}
	accounts, err := h.accountTestService.IntelligenceAccounts(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, accounts)
}

func (h *AccountHandler) IntelligenceModels(c *gin.Context) {
	if !allowIntelligence(c) {
		return
	}
	models, err := h.accountTestService.IntelligenceModels(c.Request.Context(), c.Query("account_id"))
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	response.Success(c, models)
}

// Only account-bound Responses forwarding lives here. Test-specific builders,
// retry policies, scoring and state remain in the independently deployed app.
func (h *AccountHandler) IntelligenceExecute(c *gin.Context) {
	if !allowIntelligence(c) {
		return
	}
	var request struct {
		AccountID string          `json:"account_id" binding:"required"`
		Body      json.RawMessage `json:"body" binding:"required"`
		Headers   http.Header     `json:"headers"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20)
	if c.ShouldBindJSON(&request) != nil || !json.Valid(request.Body) || strings.TrimSpace(gjson.GetBytes(request.Body, "model").String()) == "" {
		response.BadRequest(c, "A valid account-bound Responses request is required")
		return
	}
	// Copy only client identity/session hints; forwarding owns authentication and
	// the upstream URL. Caller-supplied authorization or host headers are ignored.
	headers := make(http.Header)
	for _, name := range []string{"User-Agent", "Originator", "Session-Id", "Openai-Beta", "Accept"} {
		for _, value := range request.Headers.Values(name) {
			headers.Add(name, value)
		}
	}
	result, err := h.accountTestService.ExecuteIntelligenceRequest(c.Request.Context(), request.AccountID, request.Body, headers)
	message := ""
	if err != nil {
		message = err.Error()
	}
	response.Success(c, gin.H{"status_code": result.StatusCode, "body": result.Body, "error": message})
}
