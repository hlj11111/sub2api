package admin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type securityTestAccountRepo struct {
	service.AccountRepository
	lookups int
}

func (r *securityTestAccountRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	r.lookups++
	return &service.Account{
		ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "mock-key"},
	}, nil
}

func TestAccountHandlerSecurityReportDoesNotRecoverAccount(t *testing.T) {
	repo := &securityTestAccountRepo{}
	upstream := &syncUpstreamHTTPUpstream{resp: &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Body:       io.NopCloser(strings.NewReader("private upstream message")),
	}}
	cfg := &config.Config{}
	handler := &AccountHandler{
		accountTestService: service.NewAccountTestService(repo, nil, nil, nil, nil, upstream, cfg, nil),
		rateLimitService:   service.NewRateLimitService(repo, nil, cfg, nil, nil),
	}

	router := gin.New()
	router.POST("/api/v1/admin/accounts/:id/test", handler.Test)
	body := `{"model_id":"gpt-5.4","mode":" Security ","security_level":"deep"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/4/test", strings.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
	require.Contains(t, rec.Body.String(), `"type":"security_result"`)
	require.Contains(t, rec.Body.String(), `"total":8`)
	require.Contains(t, rec.Body.String(), `"verdict":"inconclusive"`)
	require.NotContains(t, rec.Body.String(), "private upstream message")
	require.Equal(t, 1, repo.lookups, "security reports must skip account recovery")

	req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/4/test", strings.NewReader(`{"mode":"security","security_level":8}`))
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, 1, repo.lookups, "invalid options must not start a new test")
}
