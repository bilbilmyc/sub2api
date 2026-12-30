package quality

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/custom/quality/bank"
	"github.com/Wei-Shaw/sub2api/internal/custom/quality/probe"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func comparison(n int, a, b int64, c1, c2 int) sample {
	return sample{
		ID: fmt.Sprint(n), At: int64(n) * time.Hour.Milliseconds(), Paper: uint64(n + 1),
		Bindings: [2]string{fmt.Sprint("upstream-", a), fmt.Sprint("upstream-", b)},
		Sides: [2]observation{
			{Account: a, Proxy: a + 100, Correct: c1, Mistakes: map[string]int{"cache": (18 - c1) / 2, "ledger": (19 - c1) / 2}},
			{Account: b, Proxy: b + 100, Correct: c2, Mistakes: map[string]int{"cache": (18 - c2) / 2, "ledger": (19 - c2) / 2}},
		},
	}
}

func TestOwnBaselineAndControls(t *testing.T) {
	records := []sample{
		comparison(1, 35, 18, 18, 18), comparison(2, 18, 35, 18, 16), comparison(3, 35, 18, 17, 18),
		comparison(4, 41, 9, 18, 17), comparison(5, 9, 41, 17, 18), comparison(6, 41, 9, 18, 17),
		comparison(7, 18, 35, 18, 13), comparison(8, 35, 41, 12, 18),
	}
	got := trends(records, 18)
	require.Len(t, got[35], 5)
	require.Nil(t, got[35][2].Baseline)
	require.Equal(t, 17.0, *got[35][1].Baseline)
	require.Equal(t, "retest", got[35][1].State)
	require.Equal(t, "repeat", got[35][0].State)
	require.Equal(t, 17.0, *got[35][0].Baseline)
	require.Equal(t, "steady", got[41][0].State)
	require.Equal(t, "steady", got[18][0].State)

	records[7] = comparison(8, 35, 18, 12, 18)
	require.Equal(t, "repeat", trends(records, 18)[35][0].State, "same control")
	records[7] = comparison(8, 35, 41, 12, 18)
	records[7].At = records[6].At + 1000
	require.Equal(t, "retest", trends(records, 18)[35][0].State, "same time window")
	records[7] = comparison(8, 35, 41, 12, 16)
	require.Equal(t, "repeat", trends(records, 18)[35][0].State, "control also declined")
	records[7] = comparison(8, 35, 41, 12, 18)
	records[7].Bindings[0] = "different-account"
	require.Len(t, trends(records, 18)[35], 1)
	records[7] = comparison(8, 35, 41, 12, 18)
	records[7].Sides[0].Proxy++
	require.Len(t, trends(records, 18)[35], 1)
}

func TestInvalidSamplesAndMedianWindow(t *testing.T) {
	var records []sample
	for n := 1; n <= 7; n++ {
		records = append(records, comparison(n, 1, 2, 10+n, 18))
	}
	records[2].Sides[1].Missing = 1
	records[3].Sides[0].Format = 1
	records[4].Paper = records[1].Paper
	v := trends(records, 18)[1]
	require.Equal(t, 12.0, *v[1].Baseline)
	require.Equal(t, 12.5, *v[0].Baseline)
	require.True(t, v[4].Eligible)
	for i := 2; i < 4; i++ {
		require.Equal(t, "partial", v[i].State)
		require.False(t, v[i].Eligible)
	}
	for n := 8; n <= 18; n++ {
		records = append(records, comparison(n, 1, 2, 18, 18))
	}
	v = trends(records, 18)[1]
	require.Len(t, v, 10)
	require.Equal(t, 5, v[0].Count)
	require.Equal(t, 18.0, *v[0].Baseline)
}

func TestTrendArchiveAndRead(t *testing.T) {
	db := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: db.Addr(), MaxRetries: -1})
	defer func() { _ = cli.Close() }()
	m := manager{db: cli}
	ctx := context.Background()
	job := &run{summary: summary{ID: "abc", Accounts: [2]int64{35, 18}, Version: bank.Version, Model: probe.Model, Effort: probe.Effort, Total: 12, Status: "running"}, Seed: 999991, Bindings: [2]string{"private-a", "private-b"}}
	job.Started = time.Now().UnixMilli()
	require.NoError(t, m.save(job, true))
	for i := range 6 {
		job.Pairs = append(job.Pairs, pair{Family: fmt.Sprint(i), Sides: [2]*attempt{
			{Grade: "pass", Result: probe.Result{Answer: "sensitive-text", Status: "completed"}},
			{Grade: "wrong", Result: probe.Result{Answer: "sensitive-text", Status: "completed"}},
		}})
	}
	job.Pairs[1].Sides[1] = &attempt{Grade: "missing", Result: probe.Result{Status: "timeout"}}
	for i, latency := range []int64{500, 300, 0, 200, 100, 0} {
		job.Pairs[i].Sides[0].FirstMS = latency
	}
	job.Pairs[2].Sides[1].Grade = "format"
	router := gin.New()
	admin := router.Group("/admin", func(c *gin.Context) {
		if c.GetHeader("Authorization") != "local-test" {
			c.AbortWithStatus(http.StatusUnauthorized)
		}
	})
	Register(admin, cli, func(context.Context, int64) (probe.Target, error) { panic("trends must never prepare an upstream") }, func() bool { return true })
	read := func(mode string, auth bool, status int) string {
		req := httptest.NewRequest("GET", "/admin/traffic-monitor/quality/trends?mode="+mode, nil)
		if auth {
			req.Header.Set("Authorization", "local-test")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, status, w.Code)
		return w.Body.String()
	}
	read("screen", false, 401)
	read("bogus", true, 400)
	require.Contains(t, read("screen", true, 200), `"accounts":{}`)
	job.Status = "completed"
	require.NoError(t, m.save(job, false))
	require.Contains(t, read("full", true, 200), `"accounts":{}`)
	body := read("screen", true, 200)
	for _, hidden := range []string{"private-a", "sensitive-text", "999991", "Bindings", "Paper"} {
		require.NotContains(t, body, hidden)
	}
	var out struct {
		Data struct{ Accounts map[int64][]point }
	}
	require.NoError(t, json.Unmarshal([]byte(body), &out))
	require.Equal(t, 1, out.Data.Accounts[18][0].Timeouts)
	require.Equal(t, "1", out.Data.Accounts[18][0].TimeoutTask)
	require.Equal(t, 250.0, out.Data.Accounts[35][0].FirstMS)
	require.Equal(t, int64(500), out.Data.Accounts[35][0].SlowestMS)
	require.Equal(t, "0", out.Data.Accounts[35][0].SlowestTask)
	require.Equal(t, 4, out.Data.Accounts[35][0].PeerValid)
	require.Equal(t, 1, out.Data.Accounts[18][0].Format)
	require.True(t, out.Data.Accounts[35][0].Eligible)
	require.False(t, out.Data.Accounts[18][0].Eligible)
	require.Equal(t, 6, out.Data.Accounts[35][0].Correct)
	key := archiveKey(bank.Version, probe.Model, probe.Effort, 6)
	raw, err := cli.ZRange(ctx, key, 0, -1).Result()
	require.NoError(t, err)
	require.NotContains(t, strings.Join(raw, ""), "sensitive-text")
	p := cli.Pipeline()
	for i := 0; i < archiveLimit+2; i++ {
		job.ID = fmt.Sprint(i)
		job.Updated++
		job.Seed++
		archive(ctx, p, job)
	}
	_, err = p.Exec(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(archiveLimit), cli.ZCard(ctx, key).Val())
	db.FastForward(15 * 24 * time.Hour)
	require.Contains(t, read("screen", true, 200), `"accounts":{}`)
}

func TestSingleAccountVerdicts(t *testing.T) {
	for _, questions := range []int{6, 18} {
		t.Run(fmt.Sprint(questions), func(t *testing.T) {
			threshold := 2
			if questions == 18 {
				threshold = 3
			}
			var records []sample
			next := func(loss int) sample {
				r := comparison(len(records)+1, 35, 0, questions-loss, 0)
				r.Sides[1] = observation{}
				r.Bindings[1] = ""
				r.Sides[0].Mistakes = map[string]int{}
				for i := range loss {
					r.Sides[0].Mistakes[fmt.Sprint(i)]++
				}
				return r
			}
			check := func(r sample, state string) point {
				t.Helper()
				records = append(records, r)
				data := trends(records, questions)
				require.Len(t, data, 1)
				p := data[35][0]
				require.Zero(t, p.Peer)
				require.Equal(t, state, p.State)
				return p
			}
			require.Nil(t, check(next(0), "building").Baseline)
			require.Nil(t, check(next(threshold), "low").Baseline)
			check(next(0), "building")
			p := check(next(threshold), "retest")
			require.Equal(t, float64(questions), *p.Baseline)
			repeated := next(threshold)
			repeated.Paper = records[3].Paper
			check(repeated, "partial")
			incomplete := next(threshold)
			incomplete.Sides[0].Missing = 1
			check(incomplete, "partial")
			p2 := check(next(threshold), "repeat")
			require.Equal(t, p.At, p2.Since)
			require.Equal(t, *p.Baseline, *p2.Baseline)
			require.Equal(t, p.Count, p2.Count)
			check(next(0), "steady")
			check(next(threshold), "retest")
			if questions == 18 {
				same := next(3)
				same.Sides[0].Mistakes = map[string]int{"ledger": 3}
				check(same, "retest")
				check(next(threshold), "retest")
			}
			check(next(1), "steady")
		})
	}
}
