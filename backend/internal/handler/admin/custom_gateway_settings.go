package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

// Account-test defaults use a dedicated endpoint so editing a prompt cannot
// overwrite unrelated system settings from a different administrator's form.
func (h *SettingHandler) GetAccountTestPrompt(c *gin.Context) {
	response.Success(c, gin.H{"prompt": h.settingService.GetAccountTestPrompt(c.Request.Context())})
}

func (h *SettingHandler) UpdateAccountTestPrompt(c *gin.Context) {
	var body struct {
		Prompt string `json:"prompt" binding:"required,max=4096"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		response.BadRequest(c, "A test prompt of 1 to 4096 characters is required")
		return
	}
	if err := h.settingService.SetAccountTestPrompt(c.Request.Context(), body.Prompt); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	h.GetAccountTestPrompt(c)
}

func (h *SettingHandler) GetUsageAdjustments(c *gin.Context) {
	response.Success(c, h.settingService.GetUsageAdjustments())
}

// Saving rules updates both the durable setting and the concurrency-safe runtime
// snapshot; administrators do not need to restart the gateway after editing.
func (h *SettingHandler) UpdateUsageAdjustments(c *gin.Context) {
	var body config.UsageAdjustmentConfig
	if err := c.ShouldBindJSON(&body); err != nil {
		response.BadRequest(c, "Invalid usage adjustment settings")
		return
	}
	if err := h.settingService.SetUsageAdjustments(c.Request.Context(), body); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	h.GetUsageAdjustments(c)
}
