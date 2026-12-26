//go:build unit

package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Restricted keys must not acquire any new forwarding or inventory capability.
func TestIntelligenceEndpointsDenyRestrictedAdmin(t *testing.T) {
	h := &AccountHandler{}
	for _, handler := range []func(*gin.Context){h.IntelligenceAccounts, h.IntelligenceModels, h.IntelligenceExecute} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/intelligence/accounts", nil)
		c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), &adminaccess.Principal{}))
		handler(c)
		require.Equal(t, http.StatusForbidden, w.Code)
	}
}
