package monitor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// Register immediately before gateway routes. Reuse the authenticated,
// compliance-checked, audited admin group and the official Ops master switch.
func Register(r *gin.Engine, admin *gin.RouterGroup, db *redis.Client, ops *service.OpsService, secret string) func() {
	m := newMonitor(db, ops)
	m.box = hookCipher(secret)
	m.sender = newFeishu(strings.TrimSpace(os.Getenv("TRAFFIC_FEISHU_WEBHOOK")), strings.TrimSpace(os.Getenv("TRAFFIC_FEISHU_SECRET")))
	m.routes(admin)
	if db == nil || ops == nil {
		m.paused.Store(true)
		return func() {}
	}
	// A standalone router (including tests) can stop its own workers.
	// Normal server shutdown is also handled by the existing drain signal.
	ctx, cancel := context.WithCancel(context.Background())
	m.refreshSwitch(ctx)
	r.Use(m.observe)
	var workers sync.WaitGroup
	workers.Go(func() { m.run(ctx) })
	workers.Go(func() { m.runAlerts(ctx) })
	return func() { cancel(); workers.Wait() }
}

func (m *monitor) routes(admin *gin.RouterGroup) {
	api := admin.Group("/traffic-monitor", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		if !m.enabled() {
			response.Error(c, 503, "Traffic monitoring unavailable")
			c.Abort()
		}
	})
	api.PUT("/feishu", m.bind)
	api.DELETE("/feishu", m.bind)
	api.POST("/feishu/test", m.testHook)
	api.GET("", func(c *gin.Context) {
		minutes, _ := strconv.Atoi(c.DefaultQuery("minutes", "5"))
		gid, err := strconv.ParseInt(c.DefaultQuery("group", "0"), 10, 64)
		if err != nil || gid < 0 || (minutes != 5 && minutes != 15 && minutes != 60) {
			response.BadRequest(c, "Invalid window or group")
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		data, err := m.read(ctx)
		if err != nil {
			response.Error(c, 503, "Traffic snapshot unavailable")
			return
		}
		response.Success(c, data.report(minutes, gid))
	})
	api.GET("/alerts", func(c *gin.Context) {
		ctx := c.Request.Context()
		config, err := m.rules(ctx)
		if err != nil {
			response.Error(c, 503, "Rules unavailable")
			return
		}
		state, err := m.alerts(ctx)
		if err != nil {
			response.Error(c, 503, "Alerts unavailable")
			return
		}
		f, bindErr := m.destination(ctx)
		response.Success(c, gin.H{"configured": f != nil, "editable": m.box != nil && m.sender == nil, "binding_error": bindErr != nil, "rules": config, "state": state, "now": time.Now().UnixMilli()})
	})
	api.PUT("/rules", func(c *gin.Context) {
		var config rules
		dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 2048))
		dec.DisallowUnknownFields()
		if dec.Decode(&config) != nil || dec.Decode(new(any)) != io.EOF || !config.valid(time.Now()) {
			response.BadRequest(c, "Invalid rules or missing Feishu configuration")
			return
		}
		if config.Notify {
			if f, err := m.destination(c.Request.Context()); err != nil || f == nil {
				response.BadRequest(c, "Configure Feishu first")
				return
			}
		}
		buf, _ := json.Marshal(config)
		if m.db.Set(c.Request.Context(), rulesKey, buf, 0).Err() != nil {
			response.Error(c, 503, "Cannot update rules")
			return
		}
		response.Success(c, config)
	})
}
