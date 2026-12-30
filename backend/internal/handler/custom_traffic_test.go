//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/custom/monitor"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Exercise the actual Ops hooks and Redis snapshots after upstream merges.
// No real account, model call, external notification or persistent data.
func TestCustomTrafficAcceptance(t *testing.T) {
	t.Setenv("TRAFFIC_FEISHU_WEBHOOK", "")
	cli := testutil.TrafficRedis(t)
	r := gin.New()
	admin := r.Group("/api/v1/admin", func(c *gin.Context) {
		if c.GetHeader("Authorization") != "local-test" {
			c.AbortWithStatus(401)
		}
	})
	stop := monitor.Register(r, admin, cli, &service.OpsService{}, "")
	defer stop()
	entered := make(chan struct{})
	release := make(chan struct{})
	result := make(chan int, 1)
	r.POST("/v1/responses", middleware.ClientRequestID(), OpsErrorLoggerMiddleware(nil), func(c *gin.Context) {
		g := int64(12)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 7, UserID: 4, GroupID: &g, Key: "private-only"})
		setOpsRequestContext(c, "example-stream", true)
		setOpsSelectedAccount(c, 1)
		c.Set(service.OpsUpstreamErrorsKey, []*service.OpsUpstreamErrorEvent{{AccountID: 1, UpstreamStatusCode: 429, Message: "private-error"}})
		setOpsSelectedAccount(c, 2)
		c.Header("Content-Type", "text/event-stream")
		_, _ = c.Writer.WriteString("data: synthetic\n\n")
		c.Writer.Flush()
		close(entered)
		select {
		case <-release:
		case <-time.After(8 * time.Second):
			return
		}
		service.SetOpsLatencyMs(c, service.OpsTimeToFirstTokenMsKey, 250)
	})
	go func() {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/v1/responses", nil))
		result <- w.Code
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("gateway did not start")
	}
	read := func(auth string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/v1/admin/traffic-monitor?minutes=5&group=12", nil)
		req.Header.Set("Authorization", auth)
		r.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, http.StatusUnauthorized, read("").Code)
	require.Eventually(t, func() bool { return cli.ZCard(context.Background(), "custom:traffic:v1:nodes").Val() == 1 }, 4*time.Second, 100*time.Millisecond)
	w := read("local-test")
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	close(release)
	require.Equal(t, 200, <-result)

	require.Equal(t, "writing", gjson.Get(body, "data.live.0.stage").String())
	require.Equal(t, int64(2), gjson.Get(body, "data.live.0.account").Int())
	require.Eventually(t, func() bool {
		body = read("local-test").Body.String()
		return gjson.Get(body, "data.summary.total").Int() == 1
	}, 5*time.Second, 300*time.Millisecond)

	require.Equal(t, int64(0), gjson.Get(body, "data.summary.live").Int())
	require.Equal(t, int64(1), gjson.Get(body, "data.summary.ok").Int())
	require.Equal(t, int64(0), gjson.Get(body, "data.summary.first_ok").Int())
	require.Equal(t, int64(1), gjson.Get(body, "data.accounts.1.limited").Int())
	require.Equal(t, int64(250), gjson.Get(body, "data.accounts.2.ttft_p95").Int())
	require.NotContains(t, body, "private-")
	require.NotContains(t, body, "synthetic")
}
