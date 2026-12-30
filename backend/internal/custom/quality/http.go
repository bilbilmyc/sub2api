package quality

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/custom/quality/bank"
	"github.com/Wei-Shaw/sub2api/internal/custom/quality/probe"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func Register(admin *gin.RouterGroup, db *redis.Client, prepare probe.Prepare, enabled func() bool) {
	m := &manager{db: db, prepare: prepare, enabled: enabled}
	g := admin.Group("/traffic-monitor/quality", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		if db == nil || prepare == nil || !enabled() {
			response.Error(c, 503, "Quality monitoring unavailable")
			c.Abort()
		}
	})
	g.GET("", m.read)
	g.GET("/trends", m.readTrends)
	g.POST("", m.start)
	g.POST("/:id/cancel", m.stop)
	g.GET("/:id/questions/:index", m.question)
}

func (m *manager) start(c *gin.Context) {
	var input struct {
		Candidate int64  `json:"candidate"`
		Control   int64  `json:"control"`
		Mode      string `json:"mode"`
		Prior     string `json:"prior"`
		Confirm   int    `json:"confirm_calls"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 1024))
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err != nil || !jsontext.Value(raw).IsValid() || dec.Decode(&input) != nil || input.Confirm <= 0 ||
		input.Confirm != accountCount(input.Control)*map[string]int{"screen": 6, "full": 18, "extend": 12}[input.Mode] ||
		(input.Mode == "extend" && uuid.Validate(input.Prior) != nil) || (input.Mode != "extend" && input.Prior != "") {
		response.BadRequest(c, "Invalid assessment or call budget")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()
	r, paper, err := m.prepareRun(ctx, [2]int64{input.Candidate, input.Control}, input.Mode, input.Prior)
	if err != nil {
		switch {
		case errors.Is(err, errConflict):
			response.Error(c, 409, "Screening expired or configuration changed")
		case strings.HasPrefix(err.Error(), "unavailable_"):
			response.BadRequest(c, "Unavailable OpenAI OAuth account #"+strings.TrimPrefix(err.Error(), "unavailable_"))
		default:
			response.BadRequest(c, "Choose an eligible OpenAI OAuth account and a distinct control if provided")
		}
		return
	}
	if err = m.save(r, true); err != nil {
		if errors.Is(err, errConflict) || errors.Is(err, redis.TxFailedErr) {
			response.Error(c, 409, "Another assessment is active or this run has changed")
		} else {
			response.Error(c, 503, "Cannot persist assessment")
		}
		return
	}
	response.Success(c, r.summary)
	go m.work(r, paper, input.Mode)
}

func (m *manager) stop(c *gin.Context) {
	ctx := c.Request.Context()
	id := c.Param("id")
	if uuid.Validate(id) != nil || m.db.Get(ctx, lockKey).Val() != id {
		response.Error(c, 409, "Assessment not active")
		return
	}
	if m.db.Set(ctx, prefix+"stop:"+id, 1, lease).Err() != nil {
		response.Error(c, 503, "Cannot cancel assessment")
		return
	}
	response.Success(c, gin.H{"requested": true})
}

func (m *manager) read(c *gin.Context) {
	ctx := c.Request.Context()
	data, err := m.db.MGet(ctx, lockKey, historyKey).Result()
	entries := []summary{}
	if err != nil || len(data) != 2 {
		response.Error(c, 503, "Cannot read assessment history")
		return
	}
	rawHistory, ok := data[1].(string)
	if data[1] != nil && (!ok || json.Unmarshal([]byte(rawHistory), &entries) != nil) {
		response.Error(c, 503, "Cannot read assessment history")
		return
	}
	owner, _ := data[0].(string)
	entries = filter(entries, "")
	id := c.Query("id")
	if id == "" && len(entries) > 0 {
		id = entries[0].ID
	}
	var chosen any
	for i, s := range entries {
		if s.Status == "running" && s.ID != owner {
			entries[i].Status = "interrupted"
		}
		if id != s.ID {
			continue
		}
		var r run
		raw, err := m.db.Get(ctx, prefix+id).Bytes()
		if err != nil || json.Unmarshal(raw, &r) != nil {
			response.Error(c, 503, "Assessment unavailable")
			return
		}
		if r.Status == "running" && s.ID != owner {
			r.Status = "interrupted"
		}
		chosen = gin.H{"summary": r.summary, "pairs": r.Pairs, "assessment": r.Assessment}
	}
	response.Success(c, gin.H{"history": entries, "active": owner, "selected": chosen, "model": probe.Model, "effort": probe.Effort, "version": bank.Version})
}

func (m *manager) question(c *gin.Context) {
	id := c.Param("id")
	i, err := strconv.Atoi(c.Param("index"))
	if uuid.Validate(id) != nil || err != nil || i < 0 || i >= 18 {
		response.BadRequest(c, "Invalid assessment")
		return
	}
	var r run
	data, err := m.db.Get(c.Request.Context(), prefix+id).Bytes()
	if err != nil || json.Unmarshal(data, &r) != nil || r.Version != bank.Version || i >= len(r.Pairs) || r.Pairs[i].Sides[0] == nil || (!r.Single && r.Pairs[i].Sides[1] == nil) {
		response.Error(c, 404, "Question unavailable")
		return
	}
	paper, err := bank.Generate(r.Seed)
	if err == nil {
		for _, q := range paper {
			if q.Family == r.Pairs[i].Family && q.Variant == r.Pairs[i].Variant {
				response.Success(c, q)
				return
			}
		}
	}
	response.Error(c, 404, "Question unavailable")
}
