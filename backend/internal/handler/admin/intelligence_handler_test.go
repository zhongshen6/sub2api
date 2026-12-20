//go:build unit

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Embed the remaining interface so any unexpected management call fails the test.
type intelligenceSchedulingService struct {
	service.AdminService
	account service.Account
	calls   int
}

func (s *intelligenceSchedulingService) SetAccountSchedulable(_ context.Context, id int64, enabled bool) (*service.Account, error) {
	s.calls++
	if id != s.account.ID {
		return nil, service.ErrAccountNotFound
	}
	s.account.Schedulable = enabled
	return &s.account, nil
}

func TestIntelligenceSwitchUpdatesNativeAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, kind := range []string{"oauth", "apikey"} {
		t.Run(kind, func(t *testing.T) {
			svc := &intelligenceSchedulingService{account: service.Account{
				ID: 146, Platform: service.PlatformOpenAI, Type: kind,
				Status: service.StatusActive, Schedulable: true,
				Credentials: map[string]any{"untouched": "secret"},
			}}
			h := &AccountHandler{adminService: svc}
			// Exercise the exact envelope sent by the existing switch in all four tabs.
			for _, disabled := range []string{"true", "false"} {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/intelligence/dispatch", strings.NewReader(
					`{"method":"PATCH","path":"/v0/management/auth-files/status","body":{"name":"146","disabled":`+disabled+`}}`))
				c.Request.Header.Set("Content-Type", "application/json")
				h.IntelligenceDispatch(c)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				require.Contains(t, w.Body.String(), `"status_code":200`)
				require.Equal(t, disabled == "false", svc.account.Schedulable)
				require.Equal(t, service.StatusActive, svc.account.Status)
				require.Equal(t, map[string]any{"untouched": "secret"}, svc.account.Credentials)
			}
			require.Equal(t, 2, svc.calls)
		})
	}
}

func TestIntelligenceSwitchDeniesRestrictedAdmin(t *testing.T) {
	svc := &intelligenceSchedulingService{}
	h := &AccountHandler{adminService: svc}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/intelligence/dispatch", strings.NewReader(
		`{"method":"PATCH","path":"/v0/management/auth-files/status","body":{"name":"146","disabled":true}}`))
	c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), &adminaccess.Principal{}))
	h.IntelligenceDispatch(c)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Zero(t, svc.calls)
}
