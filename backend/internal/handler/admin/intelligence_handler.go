package admin

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

// This endpoint serves only the original static application, with no user data
// or capability embedded in it. All operations use the authenticated parent UI.
func (h *AccountHandler) IntelligenceUI(c *gin.Context) {
	page, err := h.accountTestService.IntelligenceUI()
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	c.Header("X-Frame-Options", "SAMEORIGIN")
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; frame-src 'self' about: blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'self'")
	c.Data(http.StatusOK, "text/html; charset=utf-8", page)
}

func (h *AccountHandler) IntelligenceDispatch(c *gin.Context) {
	// The original all-account inventory is a full-administrator operation. A
	// restricted key must not gain access through the compatibility envelope.
	if adminaccess.RestrictedFromContext(c.Request.Context()) != nil {
		response.Error(c, http.StatusForbidden, "Full administrator access is required")
		return
	}
	var request struct {
		Method string          `json:"method" binding:"required"`
		Path   string          `json:"path" binding:"required,max=2048"`
		Body   json.RawMessage `json:"body"`
	}
	if c.Request.Method == http.MethodGet {
		request.Method, request.Path = http.MethodGet, c.Query("path")
		if request.Path == "" || len(request.Path) > 2048 {
			response.BadRequest(c, "Invalid intelligence request path")
			return
		}
	} else {
		if err := c.ShouldBindJSON(&request); err != nil {
			response.BadRequest(c, "Invalid intelligence request")
			return
		}
	}
	if request.Method == http.MethodPatch && request.Path == "/v0/management/auth-files/status" {
		var change struct {
			Name     string `json:"name"`
			Disabled bool   `json:"disabled"`
		}
		if err := json.Unmarshal(request.Body, &change); err != nil {
			response.BadRequest(c, "Invalid account update")
			return
		}
		id, err := strconv.ParseInt(change.Name, 10, 64)
		if err != nil || id <= 0 {
			response.BadRequest(c, "Invalid account ID")
			return
		}
		// Use the existing admin service so scheduler caches are invalidated in
		// exactly the same way as the account management scheduling switch.
		if _, err := h.adminService.SetAccountSchedulable(c.Request.Context(), id, !change.Disabled); err != nil {
			response.ErrorFrom(c, err)
			return
		}
		response.Success(c, gin.H{"status_code": 200, "body": gin.H{"status": "ok"}})
		return
	}
	status, body, err := h.accountTestService.IntelligenceDispatch(c.Request.Context(), request.Method, request.Path, request.Body)
	if err != nil {
		body, _ = json.Marshal(gin.H{"error": err.Error()})
	}
	response.Success(c, gin.H{"status_code": status, "body": body})
}
