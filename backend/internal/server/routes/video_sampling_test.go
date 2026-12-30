package routes

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Run the async gateway against its normal Responses handler with an offline
// upload, model, MCP and Redis. Each mock tools/call returns one image.
func TestVideoTaskOAuthBatchesAndFailures(t *testing.T) {
	for _, failure := range []string{"", "video_no_frames", "video_upstream_error", "video_model_response"} {
		t.Run("result_"+failure, func(t *testing.T) {
			h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{newOAuthVideoTestAccount(101, 1, nil)})
			db := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: db.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			store := videotask.Store{Redis: client}
			h.handler.SetVideoTaskStore(store)
			tasks := &videoTasks{store: store, gateway: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, _ := gin.CreateTestContext(w)
				c.Request = r
				middleware.RequestLogger()(c)
				h.router.ServeHTTP(w, c.Request)
			}), draining: func() bool { return false },
				downloader: openaivideo.NewDownloader(nil, []int64{7100}, ""),
				enabled:    func(context.Context, *service.APIKey) bool { return true }}
			q, err := videotask.NewQueue(store, strings.Repeat("x", 32))
			require.NoError(t, err)
			tasks.queue = q
			tasks.register(h.router, func(c *gin.Context) {
				key, _ := h.apiKeyRepo.GetByKeyForAuth(c.Request.Context(), "sk-video-alice")
				c.Set(string(middleware.ContextKeyAPIKey), key)
			})
			upload := httptest.NewRecorder()
			h.router.ServeHTTP(upload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
			require.Equal(t, 200, upload.Code)
			fileID := gjson.GetBytes(upload.Body.Bytes(), "id").String()
			h.upstream.customReply = func(_ int64, req *http.Request, b []byte) *http.Response {
				switch {
				case failure == "video_model_response" && strings.Contains(req.URL.Path, "/codex/responses"):
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader("invalid"))}
				case gjson.GetBytes(b, "method").String() != "tools/call":
					return nil
				case failure == "video_no_frames":
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"isError":false,"content":[{"type":"text","text":"secret sample error"}]}}`))}
				case failure == "video_upstream_error":
					return &http.Response{StatusCode: 502, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"Video decoder failed https://test.invalid/private?sig=secret"}}`))}
				}
				return nil
			}
			body := fmt.Sprintf(`{"model":"gpt-5.4","tools":[{"type":"video_read","execution":"server","sampling_fps":60}],"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":%q},{"type":"input_text","text":"Verify frames."}]}]}`, fileID)
			post := taskRequest(h.router, "Bearer sk-video-alice", videoTaskPath, body, "same")
			require.Equal(t, 202, post.Code, post.Body.String())
			var result string
			require.Eventually(t, func() bool {
				result = taskRequest(h.router, "Bearer sk-video-alice", post.Header().Get("Location"), "", "").Body.String()
				status := gjson.Get(result, "status").String()
				return status == "completed" || status == "failed"
			}, 5*time.Second, 10*time.Millisecond)
			require.NotContains(t, result, "secret")
			report, err := store.Report(t.Context())
			require.NoError(t, err)
			require.Len(t, report.Tasks, 1)
			row := report.Tasks[0]
			require.Equal(t, failure, row.Error, result)
			require.Equal(t, failure, gjson.Get(result, "error.code").String(), result)
			if failure != "" {
				require.Equal(t, int64(502), row.HTTP)
				require.NotNil(t, row.ErrorDetail)
				require.Equal(t, int64(101), row.ErrorDetail.AccountID)
				require.NotEmpty(t, row.ErrorDetail.RequestID)
				require.NotContains(t, result, "error_detail")
				if failure == "video_upstream_error" {
					require.Equal(t, 502, row.ErrorDetail.UpstreamHTTP)
					require.Equal(t, "Video decoder failed [redacted]", row.ErrorDetail.Raw)
					require.NotContains(t, result, "decoder")
				}
				return
			}
			require.Nil(t, row.ErrorDetail)
			require.Equal(t, "completed", row.Status)
			require.NotNil(t, row.Sampling)
			require.Equal(t, 5, row.Sampling.Total)
			require.Equal(t, int64(5), gjson.Get(result, "result.video_reads.0.frames.count").Int())
			require.Equal(t, int64(155), gjson.Get(result, "result.usage.total_tokens").Int())
			views, turns, uploads := 0, 0, 0
			for _, call := range h.upstream.snapshot() {
				if call.method == "PUT" {
					uploads++
				}
				if strings.Contains(call.url, "/codex/responses") {
					turns++
					require.False(t, bytes.Contains(call.body, []byte("sampling_fps")))
				}
				if gjson.GetBytes(call.body, "method").String() == "tools/call" {
					args := gjson.GetBytes(call.body, "params.arguments")
					require.Equal(t, 60.0, args.Get("fps").Float())
					require.InDelta(t, float64(views)/5, args.Get("start").Float(), 1e-9)
					views++
					require.InDelta(t, float64(views)/5, args.Get("end").Float(), 1e-9)
				}
			}
			require.Equal(t, 5, views)
			require.Equal(t, 2, turns)
			require.Equal(t, 1, uploads)
		})
	}
}
