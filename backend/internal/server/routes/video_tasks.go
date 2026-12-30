package routes

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/custom/monitor"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/Wei-Shaw/sub2api/internal/server/drain"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/tidwall/gjson"
)

const videoTaskPath = "/v1/video/tasks"

type videoTasks struct {
	store      videotask.Store
	gateway    http.Handler
	downloader *openaivideo.Downloader
	enabled    func(context.Context, *service.APIKey) bool
	draining   func() bool
	queue      *videotask.Queue
	lookup     func(context.Context, int64) (*service.APIKey, error)
}

func RegisterVideoTaskRoutes(r *gin.Engine, gateway *handler.OpenAIGatewayHandler, auth middleware.APIKeyAuthMiddleware, cfg *config.Config, db *redis.Client, keys *service.APIKeyService) {
	g := cfg.Gateway
	// A configured base policy is required even when public access is automatic.
	if db == nil || gateway == nil || !g.CodexVideoURLEnabled || len(g.CodexVideoURLGroupIDs) == 0 {
		return
	}
	gateway.SetVideoTaskStore(videotask.Store{Redis: db})
	downloader := openaivideo.NewDownloader(g.CodexVideoURLAllowedHosts, g.CodexVideoURLGroupIDs, g.CodexVideoURLTempDir)
	downloader.SetRelay(g.VideoRelay)
	h := &videoTasks{store: videotask.Store{Redis: db}, gateway: r, downloader: downloader,
		enabled: gateway.IsVideoReadBridgeEnabledForAPIKey, draining: drain.Draining}
	var err error
	h.queue, err = videotask.NewQueue(h.store, cfg.JWT.Secret)
	if err != nil || keys == nil {
		slog.Error("video queue unavailable: missing deployment secret or key service")
		return
	}
	h.lookup = keys.GetByID
	h.register(r, gin.HandlerFunc(auth))
	go h.dispatch(context.Background())
}

func (h *videoTasks) register(r *gin.Engine, auth gin.HandlerFunc) {
	group := r.Group(videoTaskPath, func(c *gin.Context) { c.Header("Cache-Control", "private, no-store") }, auth)
	group.POST("", middleware.RequestBodyLimit(4<<20), middleware.GroupModelAllowlist(), middleware.RejectConflictingRequestFields(), h.submit)
	group.GET("/:task_id", h.get)
}

func videoOwner(key *service.APIKey) videotask.Owner {
	if key.OpenAIVideoGroupID() == nil {
		return videotask.Owner{}
	}
	return videotask.Owner{UserID: key.UserID, KeyID: key.ID, GroupID: *key.GroupID}
}

type taskOwnerKey struct{}

// Only internal dispatch carries this context value. Reject a key reassignment
// between admission and the second authentication in /v1/responses.
func checkVideoTaskOwner(c *gin.Context) bool {
	expected, ok := c.Request.Context().Value(taskOwnerKey{}).(videotask.Owner)
	if !ok {
		return true
	}
	key, _ := middleware.GetAPIKeyFromContext(c)
	if videoOwner(key) == expected {
		return true
	}
	taskError(c, 403, "access_denied")
	return false
}

func taskError(c *gin.Context, status int, code string) {
	c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"code": code}})
}

func (h *videoTasks) get(c *gin.Context) {
	key, _ := middleware.GetAPIKeyFromContext(c)
	owner := videoOwner(key)
	if !h.downloader.AllowsOpenAIGroup(owner.GroupID) {
		taskError(c, 404, "task_not_found")
		return
	}
	task, err := h.store.Get(c.Request.Context(), owner, c.Param("task_id"))
	if errors.Is(err, videotask.ErrNotFound) {
		taskError(c, 404, "task_not_found")
		return
	}
	if err != nil {
		taskError(c, 503, "task_store_unavailable")
		return
	}
	if task.Status == videotask.Processing || task.Status == videotask.Queued {
		c.Header("Retry-After", "5")
	}
	c.JSON(http.StatusOK, task)
}

func (h *videoTasks) submit(c *gin.Context) {
	key, _ := middleware.GetAPIKeyFromContext(c)
	owner := videoOwner(key)
	ctx := c.Request.Context()
	if !h.downloader.AllowsOpenAIGroup(owner.GroupID) || !h.enabled(ctx, key) {
		taskError(c, 403, "video_tasks_disabled")
		return
	}
	idem := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if len(idem) > 128 || len(c.Request.Header.Values("Idempotency-Key")) > 1 {
		taskError(c, 400, "invalid_idempotency_key")
		return
	}
	if h.draining() {
		taskError(c, 503, "server_draining")
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		taskError(c, 413, "invalid_task_body")
		return
	}
	if !jsontext.Value(body).IsValid() || gjson.GetBytes(body, "model").Type != gjson.String || strings.TrimSpace(gjson.GetBytes(body, "model").String()) == "" {
		taskError(c, 400, "invalid_video_request")
		return
	}
	sanitized, source, failure := h.downloader.Prepare(body, key.GroupID)
	if failure != nil {
		taskError(c, failure.Status, failure.Code)
		return
	}
	if _, matched, err := openaivideo.Reference(sanitized); !matched || err != nil {
		taskError(c, 400, "expected_non_streaming_video_read")
		return
	}
	// Re-enter the actual Responses stack in-process. No external loopback,
	// inherited request cancellation, shared gin.Context or second billing path.
	req, err := http.NewRequestWithContext(context.WithValue(context.Background(), taskOwnerKey{}, owner), http.MethodPost, "/v1/responses", bytes.NewReader(body))
	if err != nil {
		taskError(c, 500, "invalid_task")
		return
	}
	req.Header = c.Request.Header.Clone()
	for _, name := range []string{"Idempotency-Key", "Connection", "Upgrade", "Content-Length", "Content-Encoding", "Transfer-Encoding", "Accept-Encoding", "Expect", "X-Request-Id", "X-Client-Request-Id"} {
		req.Header.Del(name)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.RequestURI = req.URL.Path
	req.Host, req.RemoteAddr, req.TLS = c.Request.Host, c.Request.RemoteAddr, c.Request.TLS
	info := videotask.Info{Model: gjson.GetBytes(body, "model").String(), Source: source.Kind()}
	payload, err := packVideoRequest(req, key.Key, body)
	if err != nil {
		taskError(c, 500, "invalid_task")
		return
	}
	task, lease, err := h.queue.Submit(ctx, owner, idem, body, info, payload)
	if errors.Is(err, videotask.ErrQueueFull) {
		monitor.QueueFull(c)
		c.Header("Retry-After", "5")
		taskError(c, 429, err.Error())
		return
	}
	if errors.Is(err, videotask.ErrConflict) {
		taskError(c, 409, "idempotency_conflict")
		return
	}
	if err != nil {
		taskError(c, 503, "task_store_unavailable")
		return
	}
	if lease != nil {
		done := drain.TrackVideoTask()
		req = req.WithContext(lease.Context(req.Context()))
		go func() {
			defer done()
			h.run(req, task.ID, lease)
		}()
	}
	url := videoTaskPath + "/" + task.ID
	c.Header("Location", url)
	if task.Status == videotask.Processing || task.Status == videotask.Queued {
		c.Header("Retry-After", "5")
	}
	c.JSON(http.StatusAccepted, gin.H{"task_id": task.ID, "status": task.Status, "poll_url": url, "expires_at": task.ExpiresAt})
}

// The synchronous response may contain large reasoning items. Discard excess
// data and fail explicitly instead of keeping an unbounded response buffer.
type videoResponse struct {
	headers  http.Header
	body     bytes.Buffer
	status   int
	overflow bool
}

func (w *videoResponse) Header() http.Header { return w.headers }
func (w *videoResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *videoResponse) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if w.overflow || w.body.Len()+len(b) > 8<<20 {
		w.overflow = true
		return len(b), nil
	}
	return w.body.Write(b)
}
func (w *videoResponse) Flush() { w.WriteHeader(http.StatusOK) }

func (h *videoTasks) execute(req *http.Request) (result *videotask.Result, failure *videotask.Failure) {
	defer func() {
		if recover() != nil {
			result = nil
			failure = &videotask.Failure{Code: "worker_error", HTTPStatus: 500}
		}
	}()
	ctx, cancel := context.WithTimeout(req.Context(), videotask.Timeout)
	defer cancel()
	w := &videoResponse{headers: make(http.Header)}
	h.gateway.ServeHTTP(w, req.WithContext(ctx))
	if ctx.Err() != nil {
		return nil, &videotask.Failure{Code: "execution_timeout", HTTPStatus: 504}
	}
	if w.overflow {
		return nil, &videotask.Failure{Code: "response_too_large", HTTPStatus: 502}
	}
	return videotask.Extract(w.status, w.body.Bytes())
}

func (h *videoTasks) run(req *http.Request, id string, lease *videotask.Lease) {
	result, failure := h.execute(req)
	publishVideoResult(id, lease, result, failure)
}

func publishVideoResult(id string, lease *videotask.Lease, result *videotask.Result, failure *videotask.Failure) {
	// Only persistence is retried. Never repeat a possibly billed inference.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for attempt := 0; attempt < 3; attempt++ {
		err := lease.Finish(ctx, result, failure)
		if err == nil {
			return
		}
		if errors.Is(err, videotask.ErrConflict) || ctx.Err() != nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	slog.Error("video task could not publish result", "task_id", id)
}
