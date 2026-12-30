package routes

import (
	"errors"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// RegisterVideoAdmin uses the same admin authentication, ACL, audit and
// compliance middleware as group management. No client task result is returned.
func RegisterVideoAdmin(admin *gin.RouterGroup, db *redis.Client, keys *service.APIKeyService, enabled bool) {
	store := videotask.Store{Redis: db}
	api := admin.Group("/video-tasks", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		if !enabled || db == nil {
			response.Error(c, http.StatusServiceUnavailable, "Video task service is disabled")
			c.Abort()
		}
	})
	api.GET("", func(c *gin.Context) {
		summary, err := store.Report(c.Request.Context())
		if err != nil {
			response.Error(c, 503, "Video task data unavailable")
			return
		}
		response.Success(c, summary)
	})
	api.PUT("/limits", func(c *gin.Context) {
		var input struct {
			Scope string `json:"scope"`
			ID    int64  `json:"id"`
			Limit *int   `json:"limit"`
		}
		if c.ShouldBindJSON(&input) != nil || input.Limit == nil {
			response.BadRequest(c, "Expected scope, id and limit")
			return
		}
		ctx := c.Request.Context()
		if *input.Limit > 0 && (input.Scope == "keys" || input.Scope == "groups") && (keys == nil || !keys.IsVideoLimitTarget(ctx, input.Scope, input.ID)) {
			response.BadRequest(c, "Select an existing OpenAI group or API key")
			return
		}
		err := store.SetLimit(ctx, input.Scope, input.ID, *input.Limit)
		if errors.Is(err, videotask.ErrInvalidLimit) {
			response.BadRequest(c, "Invalid video concurrency limit")
			return
		}
		if err != nil {
			response.Error(c, 503, "Video task data unavailable")
			return
		}
		response.Success(c, gin.H{"updated": true})
	})
}
