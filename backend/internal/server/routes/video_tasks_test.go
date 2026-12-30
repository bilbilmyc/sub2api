package routes

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/Wei-Shaw/sub2api/internal/pkg/videorelay"
	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const asyncVideoBody = `{"model":"test","stream":false,"tools":[{"type":"video_read","execution":"server"}],"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"server","video_url":"https://cdn.example.org/clip.mp4?signature=secret"},{"type":"input_text","text":"Describe"}]}]}`

func taskRouter(t *testing.T, respond gin.HandlerFunc) (*gin.Engine, *miniredis.Miniredis) {
	return taskRouterWithRelay(t, respond, nil)
}
func taskRouterWithRelay(t *testing.T, respond gin.HandlerFunc, relay *videorelay.Client) (*gin.Engine, *miniredis.Miniredis) {
	db := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: db.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	r := gin.New()
	auth := func(c *gin.Context) {
		id, group := int64(31), int64(14)
		platform := service.PlatformOpenAI
		switch strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ") {
		case "composite":
			platform = service.PlatformComposite
		case "anthropic":
			platform = service.PlatformAnthropic
		case "owner":
		case "other":
			id++
		case "moved":
			group++
		case "swapped":
			if c.Request.URL.Path == "/v1/responses" {
				group++
			}
		default:
			c.AbortWithStatus(401)
			return
		}
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: id, UserID: 10, Key: "owner", Status: service.StatusActive, GroupID: &group, Group: &service.Group{ID: group, Platform: platform}})
	}
	r.POST("/v1/responses", auth, func(c *gin.Context) {
		if checkVideoTaskOwner(c) {
			respond(c)
		}
	})
	h := &videoTasks{store: videotask.Store{Redis: client}, gateway: r, draining: func() bool { return false },
		downloader: openaivideo.NewDownloader([]string{"cdn.example.org"}, []int64{14}, ""),
		enabled:    func(context.Context, *service.APIKey) bool { return true }}
	h.downloader.SetRelay(relay)
	q, err := videotask.NewQueue(h.store, strings.Repeat("x", 32))
	require.NoError(t, err)
	h.queue = q
	h.lookup = func(context.Context, int64) (*service.APIKey, error) {
		gid := int64(14)
		return &service.APIKey{ID: 31, UserID: 10, Key: "owner", Status: service.StatusActive, GroupID: &gid, Group: &service.Group{ID: 14, Platform: service.PlatformOpenAI}}, nil
	}
	h.register(r, auth)
	runCtx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	go h.dispatch(runCtx)
	return r, db
}
func taskRequest(r http.Handler, auth, path, body, idem string) *httptest.ResponseRecorder {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Type", "application/json")
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestVideoTaskDisconnectPollAndRetry(t *testing.T) {
	gate := make(chan struct{})
	var calls atomic.Int32
	r, db := taskRouter(t, func(c *gin.Context) {
		calls.Add(1)
		body, err := io.ReadAll(c.Request.Body)
		if err != nil || string(body) != asyncVideoBody || c.GetHeader("Idempotency-Key") != "" {
			t.Error("replay changed the payload or forwarded retry header")
		}
		select {
		case <-gate:
		case <-c.Request.Context().Done():
			t.Error("client disconnect cancelled inference")
			return
		case <-time.After(4 * time.Second):
			t.Error("submit blocked on inference")
			return
		}
		c.Data(200, "application/json", []byte(`{"status":"completed","metadata":"secret","output":[{"type":"video_read_call","status":"completed","start_seconds":1,"end_seconds":5},{"type":"reasoning","encrypted_content":"secret"},{"type":"message","content":[{"type":"output_text","text":"这里是视频内容"}]}],"usage":{"input_tokens":4,"output_tokens":3,"total_tokens":7}}`))
	})
	post := taskRequest(r, "owner", videoTaskPath, asyncVideoBody, "retry")
	require.Equal(t, 202, post.Code, post.Body.String())
	path := post.Header().Get("Location")
	require.Equal(t, path, gjson.Get(post.Body.String(), "poll_url").String())
	require.NotContains(t, post.Body.String(), "secret")
	require.Equal(t, "processing", gjson.Get(taskRequest(r, "owner", path, "", "").Body.String(), "status").String())
	require.Equal(t, 404, taskRequest(r, "other", path, "", "").Code)
	require.Equal(t, 404, taskRequest(r, "moved", path, "", "").Code)
	require.Equal(t, 401, taskRequest(r, "", path, "", "").Code)
	require.Equal(t, path, taskRequest(r, "owner", videoTaskPath, asyncVideoBody, "retry").Header().Get("Location"))
	require.Equal(t, 409, taskRequest(r, "owner", videoTaskPath, strings.Replace(asyncVideoBody, "Describe", "Changed", 1), "retry").Code)
	close(gate)
	require.Eventually(t, func() bool {
		return gjson.Get(taskRequest(r, "owner", path, "", "").Body.String(), "status").String() == "completed"
	}, 3*time.Second, 10*time.Millisecond)
	answer := taskRequest(r, "owner", path, "", "")
	require.Equal(t, "private, no-store", answer.Header().Get("Cache-Control"))
	require.Equal(t, "这里是视频内容", gjson.Get(answer.Body.String(), "result.output_text").String())
	require.Equal(t, int64(7), gjson.Get(answer.Body.String(), "result.usage.total_tokens").Int())
	require.Equal(t, int64(5), gjson.Get(answer.Body.String(), "result.video_reads.0.end_seconds").Int())
	require.Equal(t, path, taskRequest(r, "owner", videoTaskPath, asyncVideoBody, "retry").Header().Get("Location"))
	require.Equal(t, int32(1), calls.Load())
	for _, k := range db.Keys() {
		if !strings.HasPrefix(k, "video:task:v1:") {
			continue
		}
		data, err := db.Get(k)
		require.NoError(t, err)
		require.NotContains(t, data, "secret")
		require.NotContains(t, data, "Describe")
	}
	db.FastForward(25 * time.Hour)
	require.Equal(t, 404, taskRequest(r, "owner", path, "", "").Code)
}

func TestVideoTaskAdmissionAndFailure(t *testing.T) {
	r, _ := taskRouter(t, func(c *gin.Context) { c.Data(429, "text/plain", []byte("secret")) })
	require.Equal(t, 403, taskRequest(r, "moved", videoTaskPath, asyncVideoBody, "").Code)
	for _, body := range []string{`{"model":"x","input":"plain"}`, strings.Replace(asyncVideoBody, "false", "true", 1), strings.Replace(asyncVideoBody, "https:", "http:", 1), strings.Replace(asyncVideoBody, "cdn.example.org", "other.example.org", 1), strings.Replace(asyncVideoBody, `"stream":false`, `"stream":false,"background":true`, 1)} {
		require.Equal(t, 400, taskRequest(r, "owner", videoTaskPath, body, "").Code)
	}
	file := strings.Replace(asyncVideoBody, `"video_url":"https://cdn.example.org/clip.mp4?signature=secret"`, `"file_id":"file-test"`, 1)
	for k, code := range map[string]int{"owner": 429, "swapped": 403} {
		post := taskRequest(r, k, videoTaskPath, file, "")
		require.Equal(t, 202, post.Code, post.Body.String())
		require.Eventually(t, func() bool {
			v := taskRequest(r, "owner", post.Header().Get("Location"), "", "").Body.String()
			return !strings.Contains(v, "secret") && gjson.Get(v, "status").String() == "failed" && gjson.Get(v, "error.http_status").Int() == int64(code)
		}, 3*time.Second, 10*time.Millisecond)
	}
}

func TestVideoTaskAutomaticOpenAIGroups(t *testing.T) {
	cfg, err := json.Marshal(map[string]any{
		"endpoint": "https://relay.example.org/video", "hosts": []string{"demo.tos-cn-beijing.volces.com"},
		"key": make([]byte, 32), "iam_key": []byte(strings.Repeat("x", 32)), "public_all_openai_groups": true,
		"public_group_ids": []int64{14}, "iam_rules": []map[string]any{{"group_id": 14, "bucket": "demo"}},
	})
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "relay.json")
	require.NoError(t, os.WriteFile(path, cfg, 0600))
	relay, err := videorelay.Load(path)
	require.NoError(t, err)
	r, _ := taskRouterWithRelay(t, func(c *gin.Context) {
		c.JSON(200, gin.H{"status": "completed", "output": []any{
			gin.H{"type": "video_read_call", "status": "completed", "start_seconds": 0, "end_seconds": 1},
			gin.H{"type": "message", "content": []any{gin.H{"type": "output_text", "text": "verified"}}}}})
	}, relay)
	for _, auth := range []string{"composite", "anthropic"} {
		require.Equal(t, 403, taskRequest(r, auth, videoTaskPath, asyncVideoBody, "").Code)
	}
	private := strings.Replace(asyncVideoBody, "cdn.example.org/clip.mp4?signature=secret", "demo.tos-cn-beijing.volces.com/private.mp4", 1)
	denied := taskRequest(r, "moved", videoTaskPath, private, "")
	require.Equal(t, 403, denied.Code)
	require.Equal(t, "video_iam_denied", gjson.Get(denied.Body.String(), "error.code").String())
	for _, tc := range []struct{ auth, other, body string }{
		{"owner", "moved", private},
		{"moved", "owner", asyncVideoBody},
		{"moved", "owner", strings.Replace(private, ".mp4", ".mp4?X-Tos-Signature=valid", 1)},
	} {
		post := taskRequest(r, tc.auth, videoTaskPath, tc.body, "")
		require.Equal(t, 202, post.Code, post.Body.String())
		loc := post.Header().Get("Location")
		require.Equal(t, 404, taskRequest(r, tc.other, loc, "", "").Code)
		require.Eventually(t, func() bool {
			return gjson.Get(taskRequest(r, tc.auth, loc, "", "").Body.String(), "result.output_text").String() == "verified"
		}, 3*time.Second, 10*time.Millisecond)
	}
}

func TestVideoTaskQueueDispatchAfterDisconnect(t *testing.T) {
	gate := make(chan struct{})
	var calls atomic.Int32
	r, db := taskRouter(t, func(c *gin.Context) {
		i := calls.Add(1)
		if i == 1 {
			select {
			case <-gate:
			case <-time.After(6 * time.Second):
				t.Error("blocked")
			}
		}
		if i == 2 {
			body, _ := io.ReadAll(c.Request.Body)
			if string(body) != asyncVideoBody || c.GetHeader("Authorization") != "Bearer owner" || c.GetHeader("Idempotency-Key") != "" || videotask.Tracking(c.Request.Context()) == nil {
				t.Error("invalid promoted request")
			}
		}
		c.Data(200, "application/json", []byte(`{"status":"completed","output":[{"type":"video_read_call","status":"completed","start_seconds":0,"end_seconds":1},{"type":"message","content":[{"type":"output_text","text":"queued answer"}]}]}`))
	})
	db.HSet("video:ops:v1:limits", "groups:14", "1")
	post := func(id string) *httptest.ResponseRecorder {
		return taskRequest(r, "owner", videoTaskPath, asyncVideoBody, id)
	}
	first := post("first")
	require.Equal(t, 202, first.Code)
	second := post("second")
	require.Equal(t, 202, second.Code)
	require.Equal(t, "queued", gjson.Get(second.Body.String(), "status").String())
	require.Equal(t, "5", second.Header().Get("Retry-After"))
	path := second.Header().Get("Location")
	require.Equal(t, path, post("second").Header().Get("Location"))
	require.Equal(t, 404, taskRequest(r, "other", path, "", "").Code)
	poll := taskRequest(r, "owner", path, "", "")
	require.Equal(t, "queued", gjson.Get(poll.Body.String(), "status").String())
	require.Equal(t, "5", poll.Header().Get("Retry-After"))
	require.Eventually(t, func() bool { return calls.Load() == 1 }, time.Second, 10*time.Millisecond)
	close(gate)
	require.Eventually(t, func() bool {
		result := taskRequest(r, "owner", path, "", "").Body.String()
		return gjson.Get(result, "result.output_text").String() == "queued answer" && gjson.Get(result, "started_at").Int() > 0
	}, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, path, post("second").Header().Get("Location"))
	require.Equal(t, int32(2), calls.Load())
}
