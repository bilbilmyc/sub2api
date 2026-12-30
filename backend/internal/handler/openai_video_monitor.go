package handler

import (
	"context"
	"log/slog"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/custom/monitor"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// SetVideoTaskStore is called once while registering the gateway routes.
func (h *OpenAIGatewayHandler) SetVideoTaskStore(s videotask.Store) { h.videoTasks = s }

func (h *OpenAIGatewayHandler) beginSyncVideo(c *gin.Context, key *service.APIKey, model string, src *openaivideo.URLInput) (func(), bool) {
	owner := videotask.Owner{UserID: key.UserID, KeyID: key.ID, GroupID: *key.GroupID}
	_, lease, err := h.videoTasks.StartVideo(c.Request.Context(), owner, "", nil, videotask.Info{Sync: true, Model: model, Source: src.Kind()})
	if videotask.IsCapacity(err) {
		c.Header("Retry-After", "5")
		h.errorResponse(c, 429, err.Error(), "Video concurrency limit reached")
		return nil, false
	}
	if err != nil || lease == nil {
		h.errorResponse(c, 503, "video_store_unavailable", "Video concurrency control is unavailable")
		return nil, false
	}
	ctx, cancel := context.WithTimeout(lease.Context(c.Request.Context()), videotask.Timeout)
	c.Request = c.Request.WithContext(ctx)
	monitor.Request(c, model, c.GetBool(opsStreamKey))
	return func() {
		defer cancel()
		var failure *videotask.Failure
		status := c.Writer.Status()
		if status >= 400 {
			_, failure = videotask.Extract(status, nil)
		} else if !c.Writer.Written() || ctx.Err() != nil {
			failure = &videotask.Failure{Code: "execution_interrupted", HTTPStatus: 504}
		}
		save, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if err := lease.Finish(save, nil, failure); err != nil {
			slog.Warn("video monitoring completion failed", "group_id", owner.GroupID)
		}
	}, true
}
