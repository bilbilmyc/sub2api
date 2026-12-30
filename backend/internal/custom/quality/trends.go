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
	Since       int64    `json:"since,omitempty"`
	State       string   `json:"state"`
}

// Original paired archives used the number of requests as their suffix.
func archiveKey(version, model, effort string, questions int) string {
	return fmt.Sprintf("%strend:%s:%s:%s:%d", prefix, version, model, effort, 2*questions)
}

func summarize(r *run) sample {
	rec := sample{ID: r.ID, At: r.Started, Paper: r.Seed, Bindings: r.Bindings}
	for i, id := range r.Accounts[:accountCount(r.Accounts[1])] {
		x := observation{Account: id, Proxy: r.Proxies[i], Missing: r.questions(), Mistakes: map[string]int{}}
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
	key := archiveKey(r.Version, r.Model, r.Effort, r.questions())
	rec := summarize(r)
	data, _ := json.Marshal(rec)
	p.ZAdd(ctx, key, redis.Z{Score: float64(rec.At), Member: data})
	p.ZRemRangeByScore(ctx, key, "-inf", strconv.FormatInt(r.Updated-retention.Milliseconds(), 10))
	p.ZRemRangeByRank(ctx, key, 0, -archiveLimit-1)
	p.Expire(ctx, key, retention)
}

type series struct {
	binding      string
	proxy        int64
	scores       []int
	seen         map[uint64]bool
	declineSince int64
	points       []point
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

func (s *series) append(p point, questions int) {
	p.Count, p.Baseline = len(s.scores), s.median()
	p.State = "partial"
	if p.Eligible {
		threshold := 2
		if questions == 18 {
			threshold = 3
		}
		drop := p.Baseline != nil && *p.Baseline-float64(p.Correct) >= float64(threshold)
		switch {
		case drop:
			// Keep the pre-drop baseline until recovery. Only repeated losses
			// spanning multiple families on independent papers may escalate.
			p.State = "retest"
			switch {
			case len(p.Mistakes) < 2:
				s.declineSince = 0
			case s.declineSince == 0:
				s.declineSince = p.At
			case p.At-s.declineSince >= time.Hour.Milliseconds():
				p.State, p.Since = "repeat", s.declineSince
			}
		default:
			s.declineSince = 0
			switch {
			case questions-p.Correct >= threshold:
				p.State = "low"
			case p.Baseline == nil:
				p.State = "building"
			default:
				p.State = "steady"
			}
			s.scores = append(s.scores, p.Correct)
			if len(s.scores) > baselineLimit {
				s.scores = s.scores[1:]
			}
		}
	}
	s.points = append(s.points, p)
}

// Read oldest first. A paired test contributes an independent observation
// per account. A missing control answer can never invalidate a healthy side.
func trends(records []sample, questions int) map[int64][]point {
	tracks := map[int64]*series{}
	for _, r := range records {
		if r.Sides[0].Account < 1 || r.Bindings[0] == "" {
			continue
		}
		if r.Sides[1].Account != 0 && (r.Sides[0].Account == r.Sides[1].Account || r.Bindings[1] == "" || r.Bindings[0] == r.Bindings[1]) {
			continue
		}
		for i, x := range r.Sides {
			if x.Account < 1 {
				continue
			}
			s := tracks[x.Account]
			if s == nil || s.binding != r.Bindings[i] || s.proxy != x.Proxy {
				s = &series{binding: r.Bindings[i], proxy: x.Proxy, seen: map[uint64]bool{}}
				tracks[x.Account] = s
			}
			p := point{observation: x, ID: r.ID, At: r.At, Eligible: x.Missing == 0 && x.Format == 0 && !s.seen[r.Paper]}
			s.seen[r.Paper] = true
			if peer := r.Sides[1-i]; peer.Account > 0 {
				p.Peer, p.PeerCorrect, p.PeerValid = peer.Account, peer.Correct, questions-peer.Missing-peer.Format
			}
			s.append(p, questions)
		}
	}
	result := make(map[int64][]point, len(tracks))
	for id, s := range tracks {
		slices.Reverse(s.points)
		result[id] = s.points[:min(len(s.points), 10)]
	}
	return result
}

func loadSamples(ctx context.Context, db redis.Cmdable, key, stop string, limit int64) ([]sample, error) {
	cutoff := time.Now().Add(-retention).UnixMilli()
	rows, err := db.ZRangeArgs(ctx, redis.ZRangeArgs{Key: key, ByScore: true, Start: stop, Stop: strconv.FormatInt(cutoff, 10), Rev: true, Count: limit}).Result()
	if err != nil {
		return nil, err
	}
	slices.Reverse(rows)
	records := make([]sample, len(rows))
	for i, row := range rows {
		if err := json.Unmarshal([]byte(row), &records[i]); err != nil {
			return nil, err
		}
	}
	return records, nil
}

func assess(ctx context.Context, db redis.Cmdable, r *run) *point {
	key := archiveKey(r.Version, r.Model, r.Effort, r.questions())
	records, err := loadSamples(ctx, db, key, strconv.FormatInt(r.Started, 10), archiveLimit-1)
	if err != nil {
		// Keep the raw sheet available without claiming a verdict.
		return nil
	}
	points := trends(append(records, summarize(r)), r.questions())[r.Accounts[0]]
	if len(points) == 0 {
		return nil
	}
	return &points[0]
}

func (m *manager) readTrends(c *gin.Context) {
	questions := map[string]int{"screen": 6, "full": 18}[c.Query("mode")]
	if questions == 0 {
		response.BadRequest(c, "Choose screen or full")
		return
	}
	key := archiveKey(bank.Version, probe.Model, probe.Effort, questions)
	records, err := loadSamples(c.Request.Context(), m.db, key, "+inf", archiveLimit)
	if err != nil {
		response.Error(c, http.StatusServiceUnavailable, "Cannot load trends")
		return
	}
	response.Success(c, gin.H{"accounts": trends(records, questions), "version": bank.Version, "model": probe.Model, "effort": probe.Effort, "questions": questions})
}
