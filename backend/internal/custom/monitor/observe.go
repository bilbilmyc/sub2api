// Package monitor owns the custom traffic dashboard. Keep only the small
// observation hooks in the upstream gateway. No Redis I/O on the request path.
package monitor

import (
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const traceKey = "custom.traffic.trace"
const maxAttempts = 12

var modelPattern = regexp.MustCompile(`^[a-zA-Z0-9_./:-]{1,96}$`)

type attempt struct {
	Account int64 `json:"account"`
	Status  int   `json:"status,omitempty"`
}

type row struct {
	ID        string    `json:"id"`
	Request   string    `json:"request,omitempty"`
	Task      string    `json:"task,omitempty"`
	User      int64     `json:"user"`
	Key       int64     `json:"key"`
	Group     int64     `json:"group"`
	Model     string    `json:"model"`
	Stream    bool      `json:"stream"`
	Start     int64     `json:"start"`
	End       int64     `json:"end,omitempty"`
	Account   int64     `json:"account"`
	Stage     string    `json:"stage,omitempty"`
	Status    int       `json:"status,omitempty"`
	TTFT      int64     `json:"ttft,omitempty"`
	Switches  int       `json:"switches"`
	Attempts  []attempt `json:"attempts,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
}

type trace struct {
	m      *monitor
	mu     sync.Mutex
	data   row
	output atomic.Bool
}

func (m *monitor) observe(c *gin.Context) {
	// Count actual inference, not polling, billing, uploads, async submissions
	// or multi-turn WS sessions. Async video executes through /v1/responses.
	if c.Request.Method != http.MethodPost || !m.enabled() {
		return
	}
	if c.FullPath() == "/v1/video/tasks" {
		c.Set("custom.traffic.submission", m)
		return
	}
	if !inference(c.FullPath()) {
		return
	}
	tr := &trace{m: m, data: row{ID: uuid.NewString(), Start: time.Now().UnixMilli()}}
	c.Set(traceKey, tr)
	// Sync video cancels its own child context on success. Only the original
	// inbound context can indicate the client left.
	inbound := c.Request.Context()
	normal := false
	defer func() { tr.finish(c, normal, inbound.Err() != nil) }()
	c.Next()
	normal = true
}

// QueueFull counts a rejected submission separately from inference outcomes.
func QueueFull(c *gin.Context) {
	value, _ := c.Get("custom.traffic.submission")
	m, _ := value.(*monitor)
	if m == nil {
		return
	}
	key, ok := middleware.GetAPIKeyFromContext(c)
	if ok && key != nil && key.GroupID != nil {
		m.complete(row{ID: uuid.NewString(), Group: *key.GroupID, End: time.Now().UnixMilli(), Stage: "queue_full"})
	}
}

func inference(path string) bool {
	for _, suffix := range []string{"/messages", "/responses", "/responses/*subpath", "/chat/completions", "/models/*modelAction", "/interactions", "/embeddings", "/images/generations", "/images/edits", "/videos/generations", "/videos", "/videos/edits", "/videos/extensions"} {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	return false
}

func current(c *gin.Context) *trace {
	if c == nil {
		return nil
	}
	v, _ := c.Get(traceKey)
	tr, _ := v.(*trace)
	return tr
}

func (tr *trace) identify(c *gin.Context) bool {
	if tr.data.Key != 0 {
		return true
	}
	key, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || key == nil || key.ID <= 0 || key.GroupID == nil || service.GetOpsCyberPolicy(c) != nil {
		return false
	}
	tr.data.Key, tr.data.User, tr.data.Group = key.ID, key.UserID, *key.GroupID
	// Only keep the server-generated correlation ID. Never persist arbitrary
	// client headers or upstream error strings.
	if id, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string); uuid.Validate(id) == nil && len(id) == 36 {
		tr.data.Request = id
	}
	tr.data.Task = videotask.TaskID(c.Request.Context())
	return true
}

func Request(c *gin.Context, model string, stream bool) {
	tr := current(c)
	if tr == nil || model == "" {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if !tr.identify(c) {
		return
	}
	if modelPattern.MatchString(model) && !strings.HasPrefix(strings.ToLower(model), "sk-") {
		tr.data.Model = model
	}
	tr.data.Task = videotask.TaskID(c.Request.Context())
	tr.data.Stream = stream
	tr.m.add(tr)
}

func Selected(c *gin.Context, id int64) {
	tr := current(c)
	if tr == nil || id <= 0 {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if !tr.identify(c) {
		return
	}
	tr.data.Task = videotask.TaskID(c.Request.Context())
	if tr.data.Account != id {
		if tr.data.Account != 0 {
			tr.data.Switches++
		}
		tr.data.Account = id
		tr.data.addAttempt(attempt{Account: id})
		tr.output.Store(false)
	}
	tr.m.add(tr)
}

func (d *row) addAttempt(a attempt) {
	if len(d.Attempts) >= maxAttempts {
		d.Truncated = true
		d.Attempts[maxAttempts-1] = a
		return
	}
	d.Attempts = append(d.Attempts, a)
}

func Output(c *gin.Context) {
	if tr := current(c); tr != nil {
		tr.output.Store(true)
	}
}

func StreamFailure(c *gin.Context, status int) {
	if tr := current(c); tr != nil {
		tr.mu.Lock()
		tr.data.Status = status
		tr.mu.Unlock()
	}
}

func (tr *trace) snapshot() row {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	d := tr.data
	d.Attempts = append([]attempt(nil), d.Attempts...)
	switch {
	case d.Account == 0:
		d.Stage = "routing"
	case tr.output.Load():
		d.Stage = "writing"
	default:
		d.Stage = "upstream"
	}
	return d
}

func (tr *trace) finish(c *gin.Context, normal, clientGone bool) {
	tr.m.remove(tr)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if !tr.identify(c) || service.GetOpsCyberPolicy(c) != nil || c.GetBool(service.OpsSkipPassthroughKey) {
		return
	}
	d := tr.data
	d.Task = videotask.TaskID(c.Request.Context())
	d.End = time.Now().UnixMilli()
	d.TTFT = c.GetInt64(service.OpsTimeToFirstTokenMsKey)
	if d.Status < 400 {
		d.Status = c.Writer.Status()
	}
	if se, ok := service.GetOpsStreamError(c); ok {
		if se.SkipMonitoring {
			return
		}
		d.Status = se.IntendedStatus
		if d.Status < 400 {
			d.Status = 502
		}
	}
	if !normal {
		d.Status = 500
	} else if d.Status < 400 && clientGone {
		d.Status = 499
	}
	v, _ := c.Get(service.OpsUpstreamErrorsKey)
	events, _ := v.([]*service.OpsUpstreamErrorEvent)
	// Selections and upstream errors are different signals. Preserve switch
	// direction, and never charge the final account for an earlier 429.
	for _, ev := range events {
		if ev == nil || ev.SkipMonitoring || ev.AccountID <= 0 {
			continue
		}
		code := ev.UpstreamStatusCode
		if code < 400 {
			code = -1
		}
		found := false
		for i := range d.Attempts {
			if d.Attempts[i].Account == ev.AccountID && d.Attempts[i].Status == 0 {
				d.Attempts[i].Status = code
				found = true
				break
			}
		}
		if !found {
			d.addAttempt(attempt{Account: ev.AccountID, Status: code})
		}
	}
	// A same-account retry can finish successfully after a recorded error.
	if d.Status >= 200 && d.Status < 300 && d.Account > 0 && len(d.Attempts) > 0 {
		last := d.Attempts[len(d.Attempts)-1]
		if last.Account != d.Account || last.Status != 0 {
			d.addAttempt(attempt{Account: d.Account})
		}
	}
	tr.m.complete(d)
}
