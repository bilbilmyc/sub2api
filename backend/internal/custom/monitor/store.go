package monitor

import (
	"context"
	"crypto/cipher"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/Wei-Shaw/sub2api/internal/server/drain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	prefix     = "custom:traffic:v1:"
	recentKey  = prefix + "recent"
	nodesKey   = prefix + "nodes"
	maxRows    = 10000
	maxLive    = 2048
	maxPending = 4096
	liveTTL    = 12 * time.Second
)

type monitor struct {
	db      *redis.Client
	ops     *service.OpsService
	node    string
	mu      sync.Mutex
	live    map[*trace]struct{}
	pending []row
	dropped atomic.Uint64
	paused  atomic.Bool
	cacheMu sync.Mutex
	cached  *sample
	sender  *feishu
	box     cipher.AEAD
}

func newMonitor(db *redis.Client, ops *service.OpsService) *monitor {
	return &monitor{db: db, ops: ops, node: prefix + "node:" + uuid.NewString(), live: make(map[*trace]struct{})}
}

// Never read the settings table from a gateway request.
func (m *monitor) refreshSwitch(parent context.Context) {
	if m.ops == nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, time.Second)
	defer cancel()
	m.paused.Store(!m.ops.IsRealtimeMonitoringEnabled(ctx))
}

func (m *monitor) enabled() bool {
	return !m.paused.Load() && m.db != nil && (m.ops == nil || m.ops.IsMonitoringEnabled(context.Background()))
}

func (m *monitor) add(t *trace) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.live) < maxLive {
		m.live[t] = struct{}{}
	}
}

func (m *monitor) remove(t *trace) {
	m.mu.Lock()
	delete(m.live, t)
	m.mu.Unlock()
}

func (m *monitor) complete(d row) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.pending) >= maxPending {
		m.dropped.Add(1)
		return
	}
	m.pending = append(m.pending, d)
}

type nodeSnapshot struct {
	Live    []row  `json:"live"`
	Dropped uint64 `json:"dropped"`
}

func (m *monitor) flush(ctx context.Context, now time.Time) error {
	m.mu.Lock()
	batch := m.pending
	m.pending = nil
	live := make([]*trace, 0, len(m.live))
	for t := range m.live {
		live = append(live, t)
	}
	m.mu.Unlock()
	// Release the registry lock before snapshotting individual requests.
	node := nodeSnapshot{Dropped: m.dropped.Load()}
	for _, t := range live {
		node.Live = append(node.Live, t.snapshot())
	}
	raw, _ := json.Marshal(node)
	p := m.db.TxPipeline()
	p.Set(ctx, m.node, raw, liveTTL)
	p.ZAdd(ctx, nodesKey, redis.Z{Score: float64(now.UnixMilli()), Member: m.node})
	p.ZRemRangeByScore(ctx, nodesKey, "-inf", fmt.Sprint(now.Add(-liveTTL).UnixMilli()))
	p.Expire(ctx, nodesKey, 2*liveTTL)
	if len(batch) > 0 {
		members := make([]redis.Z, 0, len(batch))
		for _, d := range batch {
			buf, _ := json.Marshal(d)
			members = append(members, redis.Z{Score: float64(d.End), Member: string(buf)})
		}
		p.ZAdd(ctx, recentKey, members...)
		p.ZRemRangeByRank(ctx, recentKey, 0, -maxRows-1)
		p.ZRemRangeByScore(ctx, recentKey, "-inf", fmt.Sprint(now.Add(-time.Hour).UnixMilli()))
		p.Expire(ctx, recentKey, time.Hour)
	}
	_, err := p.Exec(ctx)
	if err != nil {
		m.dropped.Add(uint64(len(batch)))
	}
	return err
}

func (m *monitor) run(parent context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		var now time.Time
		select {
		case <-parent.Done():
			return
		case now = <-tick.C:
		}
		if m.enabled() {
			ctx, cancel := context.WithTimeout(parent, 900*time.Millisecond)
			_ = m.flush(ctx, now)
			cancel()
		} else {
			m.mu.Lock()
			m.pending = nil
			m.mu.Unlock()
		}
		if drain.Draining() {
			m.mu.Lock()
			idle := len(m.live) == 0 && len(m.pending) == 0
			m.mu.Unlock()
			if idle {
				return
			}
		}
	}
}

type sample struct {
	at      time.Time
	done    []row
	live    []row
	dropped uint64
	limited bool
}

// Coalesce dashboard readers. Neither the registry nor the request goroutine
// ever waits for this lock, Redis, account lookups or the notification service.
func (m *monitor) read(ctx context.Context) (*sample, error) {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	if m.cached != nil && time.Since(m.cached.at) < 2*time.Second {
		return m.cached, nil
	}
	now := time.Now()
	data := &sample{at: now}
	p := m.db.Pipeline()
	nodes := p.ZRangeByScore(ctx, nodesKey, &redis.ZRangeBy{Min: fmt.Sprint(now.Add(-liveTTL).UnixMilli()), Max: "+inf"})
	recent := p.ZRevRangeByScore(ctx, recentKey, &redis.ZRangeBy{Max: "+inf", Min: fmt.Sprint(now.Add(-time.Hour).UnixMilli()), Count: maxRows})
	if _, err := p.Exec(ctx); err != nil {
		return nil, err
	}
	data.limited = len(recent.Val()) == maxRows
	for _, raw := range recent.Val() {
		var d row
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			return nil, err
		}
		data.done = append(data.done, d)
	}
	if len(nodes.Val()) > 0 {
		values, err := m.db.MGet(ctx, nodes.Val()...).Result()
		if err != nil {
			return nil, err
		}
		for _, val := range values {
			if val == nil {
				continue
			}
			var item nodeSnapshot
			encoded, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("invalid traffic snapshot type")
			}
			if err := json.Unmarshal([]byte(encoded), &item); err != nil {
				return nil, err
			}
			data.dropped += item.Dropped
			data.limited = data.limited || len(item.Live) >= maxLive
			data.live = append(data.live, item.Live...)
		}
	}
	video, err := (videotask.Store{Redis: m.db}).Live(ctx)
	if err != nil {
		return nil, err
	}
	stages := map[string]string{}
	for _, v := range video.Tasks {
		switch v.Status {
		case videotask.Queued:
			data.live = append(data.live, row{ID: v.ID, Task: v.ID, Key: v.KeyID, Group: v.GroupID, Model: v.Model, Start: v.Started, Stage: "queued"})
		case videotask.Processing:
			stages[v.ID] = v.Stage
		}
	}
	for i, d := range data.live {
		if st := stages[d.Task]; st != "" {
			data.live[i].Stage = st
		}
	}
	sort.Slice(data.live, func(i, j int) bool { return data.live[i].Start < data.live[j].Start })
	m.cached = data
	return data, nil
}
