package quality

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/custom/quality/bank"
	"github.com/Wei-Shaw/sub2api/internal/custom/quality/probe"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// The trend archive is independent of the 30 raw answer sheets. It contains
// only metrics and the identifiers required for matching comparable runs.
const (
	archiveLimit  = 300
	baselineLimit = 5
	baselineMin   = 3
)

type observation struct {
	Account     int64          `json:"account"`
	Proxy       int64          `json:"proxy"`
	Correct     int            `json:"correct"`
	Format      int            `json:"format"`
	Missing     int            `json:"missing"`
	Timeouts    int            `json:"timeouts"`
	TimeoutTask string         `json:"timeout_task,omitempty"`
	SlowestTask string         `json:"slowest_task,omitempty"`
	SlowestMS   int64          `json:"slowest_ms,omitempty"`
	FirstMS     float64        `json:"first_ms,omitempty"`
	Mistakes    map[string]int `json:"mistakes"`
}

type sample struct {
	ID       string
	At       int64
	Paper    uint64
	Bindings [2]string
	Sides    [2]observation
}

type point struct {
	observation
	ID          string   `json:"id"`
	At          int64    `json:"at"`
	Peer        int64    `json:"peer"`
	PeerCorrect int      `json:"peer_correct"`
	PeerValid   int      `json:"peer_valid"`
	Eligible    bool     `json:"eligible"`
	Baseline    *float64 `json:"baseline"`
	Count       int      `json:"count"`
	State       string   `json:"state"`
}

func archiveKey(version, model, effort string, total int) string {
	return fmt.Sprintf("%strend:%s:%s:%s:%d", prefix, version, model, effort, total)
}

func summarize(r *run) sample {
	rec := sample{ID: r.ID, At: r.Started, Paper: r.Seed, Bindings: r.Bindings}
	for i, id := range r.Accounts {
		x := observation{Account: id, Proxy: r.Proxies[i], Missing: r.Total / 2, Mistakes: map[string]int{}}
		var latency []int64
		for _, p := range r.Pairs {
			a := p.Sides[i]
			if a == nil {
				continue
			}
			if a.Status == "timeout" {
				x.Timeouts++
				x.TimeoutTask = p.Family
			}
			if a.Status != "completed" {
				continue
			}
			if a.FirstMS > 0 {
				latency = append(latency, a.FirstMS)
				if a.FirstMS > x.SlowestMS {
					x.SlowestTask, x.SlowestMS = p.Family, a.FirstMS
				}
			}
			switch a.Grade {
			case "pass":
				x.Correct++
			case "wrong":
				x.Mistakes[p.Family]++
			case "format":
				x.Format++
			default:
				continue
			}
			x.Missing--
		}
		if n := len(latency); n > 0 {
			slices.Sort(latency)
			x.FirstMS = float64(latency[(n-1)/2]+latency[n/2]) / 2
		}
		rec.Sides[i] = x
	}
	return rec
}

func archive(ctx context.Context, p redis.Pipeliner, r *run) {
	if r.Status != "completed" || r.Done != r.Total || r.Total == 0 {
		return
	}
	key := archiveKey(r.Version, r.Model, r.Effort, r.Total)
	rec := summarize(r)
	data, _ := json.Marshal(rec)
	p.ZAdd(ctx, key, redis.Z{Score: float64(rec.At), Member: data})
	p.ZRemRangeByScore(ctx, key, "-inf", strconv.FormatInt(r.Updated-retention.Milliseconds(), 10))
	p.ZRemRangeByRank(ctx, key, 0, -archiveLimit-1)
	p.Expire(ctx, key, retention)
}

type signal struct {
	at   int64
	peer string
}

type series struct {
	binding string
	proxy   int64
	scores  []int
	seen    map[uint64]bool
	last    signal
	points  []point
}

func (s *series) median() *float64 {
	if len(s.scores) < baselineMin {
		return nil
	}
	sorted := slices.Clone(s.scores)
	slices.Sort(sorted)
	n := len(sorted)
	v := float64(sorted[(n-1)/2]+sorted[n/2]) / 2
	return &v
}

func (s *series) append(p point, rec sample, side, total int, peerBase *float64) {
	p.Count = len(s.scores)
	p.Baseline = s.median()
	p.State = "partial"
	if p.Eligible {
		p.State = "building"
		if p.Baseline != nil {
			p.State = "steady"
		}
		threshold := 2.0
		if total == 36 {
			threshold = 3
		}
		drop := p.Baseline != nil && *p.Baseline-float64(p.Correct) >= threshold
		peer := rec.Sides[1-side]
		behind := 0
		for family, n := range p.Mistakes {
			if n > peer.Mistakes[family] {
				behind++
			}
		}
		relative := total == 36 && peer.Correct-p.Correct >= 3 && behind >= 2
		if relative || drop {
			p.State = "retest"
		}
		// An isolated miss, speed or reasoning tokens cannot escalate. Require
		// consecutive full comparisons with two independently stable controls.
		if relative && drop && peerBase != nil && float64(peer.Correct) >= *peerBase-1 {
			other := rec.Bindings[1-side]
			if s.last.at > 0 && p.At-s.last.at >= time.Hour.Milliseconds() && other != "" && other != s.last.peer {
				p.State = "repeat"
			}
			s.last = signal{at: p.At, peer: other}
		} else {
			s.last = signal{}
		}
		s.scores = append(s.scores, p.Correct)
		if len(s.scores) > baselineLimit {
			s.scores = s.scores[1:]
		}
	}
	s.points = append(s.points, p)
}

// Redis returns observations oldest first. Take both baselines before
// appending either side. Changing role or peer preserves an account's history.
// Switching proxy or upstream identity starts a new series.
func trends(records []sample, total int) map[int64][]point {
	tracks := map[int64]*series{}
	for _, r := range records {
		if r.Sides[0].Account == r.Sides[1].Account || r.Bindings[0] == "" || r.Bindings[1] == "" || r.Bindings[0] == r.Bindings[1] {
			continue
		}
		var prior [2]*float64
		eligible := true
		for i, x := range r.Sides {
			s := tracks[x.Account]
			if s == nil || s.binding != r.Bindings[i] || s.proxy != x.Proxy {
				s = &series{binding: r.Bindings[i], proxy: x.Proxy, seen: map[uint64]bool{}}
				tracks[x.Account] = s
			}
			prior[i] = s.median()
			if x.Missing != 0 || x.Format != 0 || s.seen[r.Paper] {
				eligible = false
			}
			s.seen[r.Paper] = true
		}
		for i, x := range r.Sides {
			peer := r.Sides[1-i]
			p := point{observation: x, ID: r.ID, At: r.At, Peer: peer.Account, PeerCorrect: peer.Correct, PeerValid: total/2 - peer.Missing - peer.Format, Eligible: eligible}
			tracks[x.Account].append(p, r, i, total, prior[1-i])
		}
	}
	result := make(map[int64][]point, len(tracks))
	for id, s := range tracks {
		slices.Reverse(s.points)
		result[id] = s.points[:min(len(s.points), 10)]
	}
	return result
}

func (m *manager) readTrends(c *gin.Context) {
	total := map[string]int{"screen": 12, "full": 36}[c.Query("mode")]
	if total == 0 {
		response.BadRequest(c, "Choose screen or full")
		return
	}
	key := archiveKey(bank.Version, probe.Model, probe.Effort, total)
	cutoff := time.Now().Add(-retention).UnixMilli()
	rows, err := m.db.ZRangeArgs(c.Request.Context(), redis.ZRangeArgs{Key: key, ByScore: true, Start: strconv.FormatInt(cutoff, 10), Stop: "+inf", Count: archiveLimit}).Result()
	if err != nil {
		response.Error(c, http.StatusServiceUnavailable, "Cannot load trends")
		return
	}
	records := make([]sample, len(rows))
	for i, row := range rows {
		if json.Unmarshal([]byte(row), &records[i]) != nil {
			response.Error(c, http.StatusServiceUnavailable, "Trend data unavailable")
			return
		}
	}
	response.Success(c, gin.H{"accounts": trends(records, total), "version": bank.Version, "model": probe.Model, "effort": probe.Effort, "questions": total / 2})
}
