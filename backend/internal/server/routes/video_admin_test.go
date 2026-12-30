package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestVideoAdminAuthorizationAndLimits(t *testing.T) {
	db := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: db.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	s := videotask.Store{Redis: client}
	r := gin.New()
	group := r.Group("/admin", func(c *gin.Context) {
		if c.GetHeader("Authorization") != "admin" {
			c.AbortWithStatus(403)
		}
	})
	RegisterVideoAdmin(group, client, nil, true)
	call := func(auth, body string) *httptest.ResponseRecorder {
		method, path := "GET", "/admin/video-tasks"
		if body != "" {
			method, path = "PUT", path+"/limits"
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	body := `{"scope":"group","id":0,"limit":1}`
	require.Equal(t, 403, call("user", "").Code)
	require.Equal(t, 403, call("user", body).Code)
	for _, bad := range []string{`{"scope":"key"}`, `{"scope":"groups","limit":-1}`, `{"scope":"global","limit":33}`, `{"scope":"unknown","limit":2}`} {
		require.Equal(t, 400, call("admin", bad).Code)
	}
	require.Equal(t, 200, call("admin", body).Code)
	_, lease, err := s.Start(t.Context(), videotask.Owner{UserID: 8, GroupID: 14, KeyID: 3}, "secret", []byte("private-content"))
	require.NoError(t, err)
	_, _, err = s.Start(t.Context(), videotask.Owner{UserID: 8, GroupID: 14, KeyID: 5}, "", nil)
	require.ErrorIs(t, err, videotask.ErrGroupCapacity)
	require.NoError(t, lease.Finish(t.Context(), &videotask.Result{Text: "private-answer"}, nil))
	w := call("admin", "")
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
	raw := w.Body.String()
	require.Equal(t, int64(1), gjson.Get(raw, "data.limits.group").Int())
	require.Equal(t, "completed", gjson.Get(raw, "data.tasks.0.status").String())
	require.NotContains(t, raw, "private")
	require.NotContains(t, raw, "secret")
	require.NotContains(t, raw, "output_text")
}
