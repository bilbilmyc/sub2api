package quality

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/custom/quality/probe"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestAdminComparison(t *testing.T) {
	testAdminRun(t, false)
}
func TestAdminSingle(t *testing.T) {
	testAdminRun(t, true)
}
func testAdminRun(t *testing.T, single bool) {
	db := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: db.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = cli.Close() })
	var mu sync.Mutex
	var calls []int64
	var inputs []string
	var prepared []int64
	prep := func(_ context.Context, id int64) (probe.Target, error) {
		mu.Lock()
		prepared = append(prepared, id)
		mu.Unlock()
		return probe.Target{Account: id, Proxy: id + 1, Identity: fmt.Sprintf("private_%d", id), Send: func(_ context.Context, body []byte) (*http.Response, error) {
			mu.Lock()
			calls = append(calls, id)
			inputs = append(inputs, string(body))
			mu.Unlock()
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`data: {"type":"response.completed","response":{"model":"gpt-6.3-astra","reasoning":{"effort":"high"},"output":[{"type":"message","content":[{"type":"output_text","text":"[]"}]}]}}`))}, nil
		}}, nil
	}
	r := gin.New()
	group := r.Group("/admin")
	Register(group, cli, prep, func() bool { return true })
	call := func(method, path, body string, code int) string {
		req := httptest.NewRequest(method, "/admin/traffic-monitor/quality"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, code, w.Code, w.Body.String())
		return w.Body.String()
	}
	const screen = `{"candidate":35,"control":18,"mode":"screen","confirm_calls":12}`
	for _, bad := range []string{strings.Replace(screen, "18", "35", 1), strings.Replace(screen, "12", "36", 1), strings.Replace(screen, "{", `{"prompt":"custom",`, 1)} {
		call("POST", "", bad, 400)
	}
	start := screen
	if single {
		start = `{"candidate":35,"mode":"screen","confirm_calls":6}`
		for _, bad := range []string{
			`{"candidate":35,"mode":"screen","confirm_calls":12}`,
			`{"candidate":35,"control":18,"mode":"screen","confirm_calls":6}`,
			`{"candidate":35,"control":-1,"mode":"screen","confirm_calls":12}`,
			`{"candidate":35,"mode":"full","confirm_calls":36}`,
			`{"candidate":0,"mode":"full","confirm_calls":18}`,
		} {
			call("POST", "", bad, 400)
		}
	}
	first := call("POST", "", start, 200)
	var res struct {
		Data summary `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(first), &res))
	id := res.Data.ID
	require.NotEmpty(t, id)
	wait := func(n int) {
		require.Eventually(t, func() bool { return !db.Exists(lockKey) }, 6*time.Second, 5*time.Millisecond)
		snapshot := call("GET", "", "", 200)
		require.Contains(t, snapshot, `"status":"completed"`)
		require.NotContains(t, snapshot, "private_")
		require.NotContains(t, snapshot, "bindings")
		require.NotContains(t, snapshot, "reference")
		mu.Lock()
		defer mu.Unlock()
		require.Len(t, calls, n)
		if single {
			for _, id := range prepared {
				require.Equal(t, int64(35), id)
			}
			require.Contains(t, snapshot, `"single":true`)
			require.Contains(t, snapshot, `"assessment":{"account":35`)
			require.NotContains(t, snapshot, `"account":0`)
			require.NotContains(t, call("GET", "/trends?mode=screen", "", 200), `"0":`)
			return
		}
		for i := 0; i < n; i += 2 {
			require.Equal(t, int64(53), calls[i]+calls[i+1])
			require.Equal(t, inputs[i], inputs[i+1])
			require.NotContains(t, inputs[i], "reference")
			if i > 0 {
				require.Equal(t, calls[i], calls[i-1])
			}
		}
	}
	n := 2
	if single {
		n = 1
	}
	wait(6 * n)
	require.Contains(t, call("GET", "/"+id+"/questions/1", "", 200), "reference")
	extend := fmt.Sprintf(`{"candidate":35,"control":18,"mode":"extend","confirm_calls":24,"prior":%q}`, id)
	if single {
		call("POST", "", extend, 409)
		extend = fmt.Sprintf(`{"candidate":35,"mode":"extend","confirm_calls":12,"prior":%q}`, id)
	}
	call("POST", "", extend, 200)
	wait(18 * n)
	if single {
		require.Contains(t, call("GET", "/"+id+"/questions/17", "", 200), "reference")
		call("POST", "", `{"candidate":35,"mode":"full","confirm_calls":18}`, 200)
		wait(36)
	}
	call("POST", "", extend, 409)
	db.FastForward(15 * 24 * time.Hour)
	require.Contains(t, call("GET", "", "", 200), `"history":[]`)
}

func TestLeaseCancelAndBinding(t *testing.T) {
	db := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: db.Addr(), MaxRetries: -1})
	defer func() { _ = cli.Close() }()
	m := manager{db: cli, enabled: func() bool { return true }}
	r := &run{summary: summary{ID: "one", Status: "running"}}
	require.NoError(t, m.save(r, true))
	next := &run{summary: summary{ID: "two", Status: "running"}}
	require.Error(t, m.save(next, true))
	require.True(t, m.check(context.Background(), "one"))
	require.NoError(t, db.Set(prefix+"stop:one", "1"))
	require.False(t, m.check(context.Background(), "one"))
	db.FastForward(4 * time.Minute)
	require.NoError(t, m.save(next, true))
	require.Error(t, m.save(r, false))
	require.True(t, m.check(context.Background(), "two"))
}

func TestTally(t *testing.T) {
	pass := &attempt{Result: probe.Result{Status: "completed"}, Grade: "pass"}
	fail := &attempt{Result: probe.Result{Status: "completed"}, Grade: "wrong"}
	r := run{summary: summary{Status: "completed"}}
	for i := range 6 {
		for j := range 3 {
			p := pair{Family: fmt.Sprint(i), Variant: j, Sides: [2]*attempt{pass, pass}}
			if i < 3 && j == 0 {
				p.Sides[0] = fail
			}
			r.Pairs = append(r.Pairs, p)
		}
	}
	r.tally()
	require.True(t, r.Review)
	require.Equal(t, [2]int{15, 18}, r.Correct)
	r.Pairs[1].Sides[1] = &attempt{Result: probe.Result{Status: "completed"}, Grade: "format"}
	r.Pairs[15].Sides[0] = &attempt{Result: probe.Result{Status: "incomplete"}, Grade: "missing"}
	r.tally()
	require.False(t, r.Review)
	require.Equal(t, 17, r.Paired)
	require.Equal(t, 16, r.Valid)
	require.Equal(t, 4, r.Clean)
}
