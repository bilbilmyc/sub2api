package monitor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func setup(t *testing.T) (*monitor, *miniredis.Miniredis) {
	db := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: db.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = cli.Close() })
	return newMonitor(cli, nil), db
}

func key(c *gin.Context) {
	id := int64(14)
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 32, UserID: 7, GroupID: &id, Key: "sk-never-store-this"})
}

func TestTrafficLiveRecoveredAndPrivacy(t *testing.T) {
	m, db := setup(t)
	ctx := context.Background()
	other := newMonitor(m.db, nil)
	r := gin.New()
	r.Use(m.observe, middleware.ClientRequestID(), key)
	r.POST("/v1/responses", func(c *gin.Context) {
		Request(c, "model-name", true)
		Selected(c, 21)
		Selected(c, 21)
		c.Set(service.OpsUpstreamErrorsKey, []*service.OpsUpstreamErrorEvent{{AccountID: 21, UpstreamStatusCode: 429, Message: "no-private-text", UpstreamURL: "https://private-url", UpstreamResponseBody: "private-body"}})
		Selected(c, 42)
		Output(c)
		service.SetOpsLatencyMs(c, service.OpsTimeToFirstTokenMsKey, 370)
		require.NoError(t, m.flush(ctx, time.Now()))
		d, err := other.read(ctx)
		require.NoError(t, err)
		rep := d.report(5, 14)
		require.Len(t, rep.Live, 1)
		require.Equal(t, "writing", rep.Live[0].Stage)
		require.Equal(t, int64(42), rep.Live[0].Account)
		require.Equal(t, 1, rep.Live[0].Switches)
		require.NotEmpty(t, rep.Live[0].Request)
		c.String(200, "private-answer")
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/v1/responses", strings.NewReader("private-prompt")))
	require.Equal(t, 200, w.Code)
	require.NoError(t, m.flush(ctx, time.Now()))
	data, err := m.read(ctx)
	require.NoError(t, err)
	rep := data.report(5, 0)
	require.Empty(t, rep.Live)
	require.Len(t, rep.Recent, 1)
	require.Equal(t, 1, rep.Summary.OK)
	require.Equal(t, 0, rep.Summary.FirstOK)
	require.Equal(t, 1, rep.Accounts[21].Limited)
	require.Equal(t, 0, rep.Accounts[21].OK)
	require.Equal(t, 1, rep.Accounts[42].OK)
	require.Equal(t, int64(370), rep.Accounts[42].TTFTP95)
	require.Equal(t, 1, rep.Groups[14].Switched)
	require.Empty(t, data.report(5, 22).Accounts)
	require.NotContains(t, db.Dump(), "private-")
	require.NotContains(t, db.Dump(), "sk-never")
	db.FastForward(61 * time.Minute)
	require.False(t, db.Exists(recentKey))
	require.False(t, db.Exists(m.node))
}

func TestTrafficSSEAndBypass(t *testing.T) {
	m, _ := setup(t)
	r := gin.New()
	r.Use(m.observe)
	r.POST("/v1/responses", func(c *gin.Context) {
		if c.Query("noauth") == "" {
			key(c)
		}
		Request(c, "https://private/?token", true)
		Selected(c, 5)
		if c.Query("skip") != "" {
			c.Set(service.OpsSkipPassthroughKey, true)
		}
		service.MarkOpsStreamError(c, "upstream_error", "private", 503)
		c.Status(200)
	})
	r.POST("/v1/video/tasks", key, func(c *gin.Context) { Request(c, "model", false) })
	for _, path := range []string{"/v1/responses", "/v1/responses?noauth=1", "/v1/responses?skip=1", "/v1/video/tasks"} {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", path, nil))
	}
	require.Len(t, m.pending, 1)
	require.Equal(t, 503, m.pending[0].Status)
	require.Empty(t, m.pending[0].Model)
}

func TestTrafficVideoQueue(t *testing.T) {
	m, _ := setup(t)
	s := videotask.Store{Redis: m.db}
	ctx := context.Background()
	q, err := videotask.NewQueue(s, strings.Repeat("x", 48))
	require.NoError(t, err)
	require.NoError(t, s.SetLimit(ctx, "global", 0, 1))
	owner := videotask.Owner{UserID: 7, KeyID: 32, GroupID: 14}
	info := videotask.Info{Model: "video", Source: "public"}
	a, lease, err := q.Submit(ctx, owner, "once", []byte("first"), info, []byte("payload"))
	require.NoError(t, err)
	require.Equal(t, a.ID, videotask.TaskID(lease.Context(ctx)))
	b, _, err := q.Submit(ctx, owner, "twice", []byte("second"), info, []byte("payload"))
	require.NoError(t, err)
	require.Equal(t, videotask.Queued, b.Status)
	videotask.Stage(lease.Context(ctx), "analyzing", 0)
	tr := &trace{m: m, data: row{ID: "1", Task: a.ID, Group: 14}}
	m.add(tr)
	require.NoError(t, m.flush(ctx, time.Now()))
	d, err := m.read(ctx)
	require.NoError(t, err)
	rep := d.report(5, 14)
	require.Equal(t, 1, rep.Summary.Queued)
	require.Equal(t, 1, rep.Summary.Live)
	require.Equal(t, "analyzing", rep.Live[0].Stage)
	require.Zero(t, rep.Summary.Total)
}

func TestTrafficAPI(t *testing.T) {
	m, _ := setup(t)
	r := gin.New()
	m.routes(r.Group("/admin", func(c *gin.Context) {
		if c.GetHeader("Authorization") != "admin" {
			c.AbortWithStatus(403)
		}
	}))
	call := func(method, path, body, auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/admin/traffic-monitor"+path, strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, 403, call("GET", "", "", "").Code)
	require.Equal(t, 403, call("PUT", "/rules", "{}", "user").Code)
	require.Equal(t, 400, call("GET", "?minutes=0", "", "admin").Code)
	require.Equal(t, 400, call("GET", "?group=-1", "", "admin").Code)
	require.Equal(t, 200, call("GET", "", "", "admin").Code)
	for _, bad := range []string{`{}`, `{"minimum":1,"notify":true}`, `{"minimum":1,"success":101}`, `{"minimum":1,"webhook":"url"}`} {
		require.Equal(t, 400, call("PUT", "/rules", bad, "admin").Code)
	}
	m.sender = newFeishu("https://open.feishu.cn/open-apis/bot/v2/hook/abcd1234abcd1234", "secret")
	require.Equal(t, 200, call("PUT", "/rules", `{"minimum":34,"switch":7}`, "admin").Code)
	w := call("GET", "/alerts", "", "admin")
	require.Contains(t, w.Body.String(), `"switch":7`)
	require.NotContains(t, w.Body.String(), "abcd")
	require.NotContains(t, w.Body.String(), "secret")
	require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
}

func TestTrafficAlertTransitions(t *testing.T) {
	state := alertState{Active: map[string]event{}, Since: map[int64]int64{}}
	r := rules{Success: 95, Minimum: 50, Offline: true, Streak: 5, Queue: 120}
	rep := report{Now: time.Now().UnixMilli(), Summary: stats{Total: 49, OK: 39}}
	groups := map[int64]*service.GroupAvailability{5: {TotalAccounts: 2}}
	require.Empty(t, state.evaluate(r, rep, groups))
	rep.Summary.Total = 50
	require.Len(t, state.evaluate(r, rep, groups), 1)
	require.Empty(t, state.evaluate(r, rep, groups))
	rep.Now += 60001
	rep.Summary.Total = 0
	rep.Accounts = map[int64]*stats{7: {Streak: 5, Total: 5}}
	rep.Live = []row{{Stage: "queued", Start: rep.Now - 122000}}
	require.Len(t, state.evaluate(r, rep, groups), 3)
	require.Len(t, state.Active, 4)
	rep.Summary = stats{Total: 100, OK: 100}
	rep.Accounts[7] = &stats{Total: 1, OK: 1}
	groups[5].AvailableCount = 1
	rep.Live = nil
	changes := state.evaluate(r, rep, groups)
	require.Len(t, changes, 4)
	for _, e := range changes {
		require.True(t, e.Recovered)
	}
	require.Empty(t, state.Active)
}

func TestTrafficFeishuLocal(t *testing.T) {
	require.Nil(t, newFeishu("http://localhost/anything", ""))
	require.Nil(t, newFeishu("https://open.feishu.cn.evil.test/open-apis/bot/v2/hook/abcdefgh12345678", ""))
	m, db := setup(t)
	ctx := context.Background()
	got := make(chan []byte, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- b
		_, _ = io.WriteString(w, `{"code":0}`)
	}))
	defer srv.Close()
	m.sender = &feishu{srv.URL, "test-secret", srv.Client()}
	config, _ := json.Marshal(rules{Notify: true, Minimum: 1, Success: 95})
	require.NoError(t, m.db.Set(ctx, rulesKey, config, 0).Err())
	m.complete(row{ID: "1", Status: 502, Group: 12, End: time.Now().UnixMilli()})
	require.NoError(t, m.flush(ctx, time.Now()))
	require.NoError(t, m.evaluate(ctx))
	require.NoError(t, m.evaluate(ctx))
	require.Len(t, got, 1)
	var body map[string]any
	raw := <-got
	require.NoError(t, json.Unmarshal(raw, &body))
	require.NotEmpty(t, body["sign"])
	require.Contains(t, string(raw), "分组 #12")
	require.NotContains(t, string(raw), "test-secret")
	db.FastForward(31 * time.Second)
	require.NoError(t, m.evaluate(ctx))
	require.Empty(t, got)
	state, err := m.alerts(ctx)
	require.NoError(t, err)
	require.Len(t, state.History, 2)
	require.Equal(t, "sent", state.History[0].Delivery)
}

func TestTrafficConcurrentAndUnavailable(t *testing.T) {
	m, db := setup(t)
	r := gin.New()
	r.Use(m.observe, key)
	r.POST("/v1/messages", func(c *gin.Context) {
		Request(c, "test", true)
		Selected(c, 1)
		Output(c)
		Selected(c, 2)
		c.String(200, "ok")
	})
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() { r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/messages", nil)) })
	}
	for range 3 {
		require.NoError(t, m.flush(context.Background(), time.Now()))
	}
	wg.Wait()
	require.NoError(t, m.flush(context.Background(), time.Now()))
	require.Equal(t, int64(64), m.db.ZCard(context.Background(), recentKey).Val())
	db.Close()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/v1/messages", nil))
	require.Equal(t, 200, w.Code)
	require.Error(t, m.flush(context.Background(), time.Now()))
	require.Equal(t, uint64(1), m.dropped.Load())
}

func TestTrafficChildCanceledIsNotClientDisconnect(t *testing.T) {
	m, _ := setup(t)
	r := gin.New()
	r.Use(m.observe, key)
	r.POST("/v1/responses", func(c *gin.Context) {
		Request(c, "model", false)
		child, cancel := context.WithCancel(c.Request.Context())
		c.Request = c.Request.WithContext(child)
		defer cancel()
		Selected(c, 1)
		c.String(200, "ok")
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/responses", nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "POST", "/v1/responses", nil))
	require.Len(t, m.pending, 2)
	require.Equal(t, 200, m.pending[0].Status)
	require.Equal(t, 499, m.pending[1].Status)
}

func TestTrafficQueueFullNotInference(t *testing.T) {
	m, _ := setup(t)
	r := gin.New()
	r.Use(m.observe, key)
	r.POST("/v1/video/tasks", func(c *gin.Context) {
		QueueFull(c)
		c.Status(429)
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/video/tasks", nil))
	require.Len(t, m.pending, 1)
	sample := sample{at: time.Now(), done: m.pending}
	rep := sample.report(5, 0)
	require.Zero(t, rep.Summary.Total)
	require.Zero(t, rep.Summary.Limited)
	require.Equal(t, 1, rep.Groups[14].Rejected)
	state, err := m.alerts(context.Background())
	require.NoError(t, err)
	rules, err := m.rules(context.Background())
	require.NoError(t, err)
	events := state.evaluate(rules, rep, nil)
	require.Len(t, events, 1)
	require.Equal(t, "full", events[0].Kind)
	rules.Full = false
	require.Empty(t, state.evaluate(rules, rep, nil))
	require.Empty(t, state.Active)
}

func TestTrafficFeishuFailedAndMuted(t *testing.T) {
	m, db := setup(t)
	ctx := context.Background()
	got := make(chan bool, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		got <- true
		_, _ = io.WriteString(w, `{"code":11232}`)
	}))
	defer srv.Close()
	m.sender = &feishu{srv.URL, "", srv.Client()}
	cfg := rules{Notify: true, Minimum: 1, Success: 95}
	setRules := func() {
		config, err := json.Marshal(cfg)
		require.NoError(t, err)
		require.NoError(t, m.db.Set(ctx, rulesKey, config, 0).Err())
	}
	setRules()
	m.cached = &sample{at: time.Now(), done: []row{{Status: 500, End: time.Now().UnixMilli(), Group: 1}}}
	require.NoError(t, m.evaluate(ctx))
	state, err := m.alerts(ctx)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "failed", state.History[0].Delivery)
	db.FastForward(31 * time.Second)
	cfg.MuteUntil = time.Now().Add(time.Hour).UnixMilli()
	setRules()
	m.cached = &sample{at: time.Now(), done: []row{{Status: 200, End: time.Now().UnixMilli(), Group: 1}}}
	require.NoError(t, m.evaluate(ctx))
	state, err = m.alerts(ctx)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "muted", state.History[0].Delivery)
	require.True(t, state.History[0].Recovered)
}

func TestTrafficWindowAndStreak(t *testing.T) {
	now := time.Now()
	data := sample{at: now}
	for i, code := range []int{500, 502, 200, 502, 200} {
		data.done = append(data.done, row{Group: 3, Account: 9, Attempts: []attempt{{Account: 9}}, Status: code, End: now.Add(-time.Duration(i) * time.Minute * 2).UnixMilli()})
	}
	short := data.report(5, 0)
	require.Equal(t, 3, short.Summary.Total)
	require.Equal(t, 2, short.Accounts[9].Streak)
	require.Equal(t, 5, data.report(15, 3).Summary.Total)
	require.Zero(t, data.report(15, 4).Summary.Total)
}

func TestTrafficBindingProtection(t *testing.T) {
	m, db := setup(t)
	m.box = hookCipher(strings.Repeat("a", 32))
	r := gin.New()
	m.routes(r.Group("/admin", func(c *gin.Context) {
		if c.GetHeader("Authorization") != "admin" {
			c.AbortWithStatus(401)
		}
	}))
	call := func(method, path, body, auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/admin/traffic-monitor/"+path, strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	const input = `{"webhook":"https://open.feishu.cn/open-apis/bot/v2/hook/example-hook-fake-1234","secret":"never-show-test-value"}`
	require.Equal(t, 401, call("PUT", "feishu", input, "").Code)
	require.Equal(t, 401, call("POST", "feishu/test", "", "").Code)
	require.Equal(t, 400, call("POST", "feishu/test", "", "admin").Code)
	for _, b := range []string{strings.Replace(input, "open.feishu.cn", "other.example", 1), strings.Replace(input, "https://", "http://", 1), strings.Replace(input, "example-hook", "?example-hook", 1), input + input} {
		require.Equal(t, 400, call("PUT", "feishu", b, "admin").Code)
	}
	require.Equal(t, 200, call("PUT", "feishu", input, "admin").Code)
	require.NotContains(t, db.Dump(), "example-hook")
	require.NotContains(t, db.Dump(), "never-show-test-value")
	ctx := context.Background()
	peer := newMonitor(m.db, nil)
	peer.box = hookCipher(strings.Repeat("a", 32))
	f, err := peer.destination(ctx)
	require.NoError(t, err)
	require.Equal(t, "never-show-test-value", f.secret)
	require.Equal(t, 200, call("PUT", "rules", `{"minimum":50,"notify":true}`, "admin").Code)
	payload := call("GET", "alerts", "", "admin").Body.String()
	require.Contains(t, payload, `"configured":true`)
	require.Contains(t, payload, `"editable":true`)
	require.NotContains(t, payload, "example-hook")
	require.NotContains(t, payload, "never-show-test-value")
	require.Equal(t, 200, call("PUT", "feishu", input, "admin").Code)
	cfg, err := peer.rules(ctx)
	require.NoError(t, err)
	require.False(t, cfg.Notify)
	peer.box = hookCipher(strings.Repeat("b", 32))
	_, err = peer.destination(ctx)
	require.Error(t, err)
	require.Equal(t, 200, call("DELETE", "feishu", "", "admin").Code)
	require.False(t, db.Exists(hookKey))
}

func TestTrafficTestNotification(t *testing.T) {
	m, _ := setup(t)
	sent := make(chan []byte, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent <- body
		_, _ = io.WriteString(w, `{"code":0}`)
	}))
	defer srv.Close()
	m.sender = &feishu{srv.URL, "local", srv.Client()}
	r := gin.New()
	m.routes(r.Group("/admin"))
	for _, want := range []int{200, 429} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/admin/traffic-monitor/feishu/test", nil))
		require.Equal(t, want, w.Code)
	}
	require.Len(t, sent, 1)
	require.Contains(t, string(<-sent), "管理员手动发送")
}
