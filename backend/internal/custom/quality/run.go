// Package quality runs explicit admin assessments, isolated from business
// scheduling, health-state writes, recovery, billing and notifications.
package quality

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/custom/quality/bank"
	"github.com/Wei-Shaw/sub2api/internal/custom/quality/probe"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	prefix     = "custom:quality:v1:"
	lockKey    = prefix + "active"
	historyKey = prefix + "history"
	lease      = 3 * time.Minute
	retention  = 14 * 24 * time.Hour
)

var errConflict = errors.New("assessment already active or expired")

type manager struct {
	db      *redis.Client
	prepare probe.Prepare
	enabled func() bool
}

type attempt struct {
	probe.Result
	Grade string `json:"grade"`
}

type pair struct {
	Family  string      `json:"family"`
	Variant int         `json:"variant"`
	Sides   [2]*attempt `json:"sides"`
}

type summary struct {
	ID       string   `json:"id"`
	Version  string   `json:"version"`
	Model    string   `json:"model"`
	Effort   string   `json:"effort"`
	Single   bool     `json:"single"`
	Accounts [2]int64 `json:"accounts"`
	Proxies  [2]int64 `json:"proxies"`
	Started  int64    `json:"started"`
	Updated  int64    `json:"updated"`
	Status   string   `json:"status"`
	Total    int      `json:"total"`
	Done     int      `json:"done"`
	Paired   int      `json:"paired"`
	Valid    int      `json:"valid"`
	Correct  [2]int   `json:"correct"`
	Formats  [2]int   `json:"formats"`
	Only     [2]int   `json:"only"`
	Clean    int      `json:"clean"`
	Behind   int      `json:"behind"`
	Gap      int      `json:"gap"`
	Review   bool     `json:"review"`
}

type run struct {
	summary
	Seed       uint64    `json:"seed,string"`
	Bindings   [2]string `json:"bindings"`
	Assessment *point    `json:"assessment,omitempty"`
	Pairs      []pair    `json:"pairs"`
}

// Keep the original two slots on disk for compatibility with paired runs.
// A single run never prepares or sends a request to the unused slot.
func accountCount(control int64) int {
	if control == 0 {
		return 1
	}
	return 2
}

func (r *run) questions() int {
	return r.Total / accountCount(r.Accounts[1])
}

func (r *run) canExtend() bool {
	if r.Status != "completed" || r.questions() != 6 || r.Done != r.Total {
		return false
	}
	if r.Single {
		return r.Valid+r.Formats[0] == 6
	}
	return r.Paired == 6
}

func (r *run) tally() {
	type block struct{ valid, gap int }
	groups := map[string]*block{}
	s := &r.summary
	s.Done, s.Valid, s.Paired, s.Clean, s.Behind, s.Gap = 0, 0, 0, 0, 0, 0
	s.Correct, s.Formats, s.Only = [2]int{}, [2]int{}, [2]int{}
	for _, p := range r.Pairs {
		for side, a := range p.Sides {
			if a != nil {
				s.Done++
				if a.Grade == "format" {
					s.Formats[side]++
				}
			}
		}
		a, b := p.Sides[0], p.Sides[1]
		if s.Single {
			if a != nil && a.Status == "completed" && (a.Grade == "pass" || a.Grade == "wrong") {
				s.Valid++
				if a.Grade == "pass" {
					s.Correct[0]++
				}
			}
			continue
		}
		if a == nil || b == nil || a.Status != "completed" || b.Status != "completed" {
			continue
		}
		s.Paired++
		if a.Grade == "format" || b.Grade == "format" {
			continue
		}
		s.Valid++
		if groups[p.Family] == nil {
			groups[p.Family] = new(block)
		}
		g := groups[p.Family]
		g.valid++
		for i, x := range p.Sides {
			if x.Grade == "pass" {
				s.Correct[i]++
				if p.Sides[1-i].Grade != "pass" {
					s.Only[i]++
					g.gap += 2*i - 1
				}
			}
		}
	}
	for _, g := range groups {
		if g.valid != 3 {
			continue
		}
		s.Clean++
		s.Gap += g.gap
		if g.gap > 0 {
			s.Behind++
		}
	}
	s.Review = s.Status == "completed" && s.Clean >= 5 && s.Behind >= 2 && s.Gap >= 3
}

func bind(t probe.Target) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(t.Identity))) }

func (m *manager) prepareRun(ctx context.Context, ids [2]int64, mode, prior string) (*run, []bank.Question, error) {
	if ids[0] < 1 || ids[1] < 0 || ids[0] == ids[1] {
		return nil, nil, errors.New("invalid account IDs")
	}
	n := accountCount(ids[1])
	r := &run{Seed: rand.Uint64(), summary: summary{ID: uuid.NewString(), Version: bank.Version, Model: probe.Model, Effort: probe.Effort, Accounts: ids, Started: time.Now().UnixMilli(), Single: n == 1, Total: 6 * n}}
	if mode == "full" {
		r.Total = 18 * n
	}
	if mode == "extend" {
		raw, err := m.db.Get(ctx, prefix+prior).Bytes()
		if err != nil || json.Unmarshal(raw, r) != nil || r.ID != prior || !r.canExtend() || r.Single != (n == 1) || r.Accounts != ids || r.Version != bank.Version || r.Model != probe.Model || r.Effort != probe.Effort || time.Since(time.UnixMilli(r.Started)) > 30*time.Minute {
			return nil, nil, errConflict
		}
		r.Total = 18 * n
	}
	r.Assessment = nil
	for i, id := range ids[:n] {
		t, err := m.prepare(ctx, id)
		if err != nil || t.Account != id || t.Identity == "" || t.Send == nil {
			return nil, nil, fmt.Errorf("unavailable_%d", id)
		}
		if mode == "extend" && (r.Bindings[i] != bind(t) || r.Proxies[i] != t.Proxy) {
			return nil, nil, errConflict
		}
		r.Bindings[i] = bind(t)
		r.Proxies[i] = t.Proxy
	}
	if r.Bindings[0] == r.Bindings[1] {
		return nil, nil, errors.New("same upstream account")
	}
	paper, err := bank.Generate(r.Seed)
	if err != nil {
		return nil, nil, err
	}
	r.Status = "running"
	return r, paper, nil
}

// A single distributed lease bounds test traffic across all replicas. Every
// request renews it for longer than the request deadline. No crash replay.
func (m *manager) save(r *run, begin bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r.Updated = time.Now().UnixMilli()
	r.tally()
	return m.db.Watch(ctx, func(tx *redis.Tx) error {
		owner, err := tx.Get(ctx, lockKey).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		if (begin && owner != "") || (!begin && owner != r.ID) {
			return errConflict
		}
		if begin && r.Done > 0 {
			var old run
			raw, err := tx.Get(ctx, prefix+r.ID).Bytes()
			if err != nil || json.Unmarshal(raw, &old) != nil || !old.canExtend() || old.Accounts != r.Accounts || old.Updated == 0 || old.Seed != r.Seed {
				return errConflict
			}
		}
		var entries []summary
		hist, err := tx.Get(ctx, historyKey).Bytes()
		if err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		if err == nil && json.Unmarshal(hist, &entries) != nil {
			return errors.New("history unreadable")
		}
		entries = filter(entries, r.ID)
		entries = append([]summary{r.summary}, entries...)
		var expired string
		if len(entries) > 30 {
			expired = entries[30].ID
			entries = entries[:30]
		}
		// Freeze the decision alongside the answer sheet so later runs cannot
		// change the explanation the administrator saw at completion.
		if r.Single && r.Status == "completed" && r.Done == r.Total {
			r.Assessment = assess(ctx, tx, r)
		}
		index, _ := json.Marshal(entries)
		data, _ := json.Marshal(r)
		_, err = tx.TxPipelined(ctx, func(p redis.Pipeliner) error {
			p.Set(ctx, prefix+r.ID, data, retention)
			p.Set(ctx, historyKey, index, retention)
			if expired != "" {
				p.Del(ctx, prefix+expired)
			}
			if r.Status == "running" {
				p.Set(ctx, lockKey, r.ID, lease)
			} else {
				archive(ctx, p, r)
				p.Del(ctx, lockKey, prefix+"stop:"+r.ID)
			}
			return nil
		})
		return err
	}, lockKey, historyKey, prefix+r.ID)
}

func filter(entries []summary, skip string) []summary {
	return slices.DeleteFunc(entries, func(s summary) bool { return s.ID == skip || time.Since(time.UnixMilli(s.Updated)) >= retention })
}

func (m *manager) check(ctx context.Context, id string) bool {
	if !m.enabled() {
		return false
	}
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	keys, err := m.db.MGet(c, lockKey, prefix+"stop:"+id).Result()
	return err == nil && keys[0] == id && keys[1] == nil
}

func (m *manager) execute(ctx context.Context, r *run, q bank.Question, side int) *attempt {
	id := r.Accounts[side]
	lookup, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	t, err := m.prepare(lookup, id)
	if err != nil || t.Account != id || bind(t) != r.Bindings[side] || t.Proxy != r.Proxies[side] || t.Send == nil {
		return &attempt{Result: probe.Result{Account: id, Proxy: r.Proxies[side], Status: "account_changed", Reasoning: -1, Cached: -1}, Grade: "missing"}
	}
	x := probe.Execute(ctx, id, t.Proxy, q.Prompt, t.Send)
	grade := "missing"
	if x.Status == "completed" {
		grade = q.Grade(x.Answer)
	}
	return &attempt{Result: x, Grade: grade}
}

func (m *manager) work(r *run, paper []bank.Question, mode string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	defer func() {
		if recover() != nil {
			r.Status = "interrupted"
		}
		if r.Status == "running" {
			r.Status = "interrupted"
		}
		_ = m.save(r, false)
	}()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !m.check(ctx, r.ID) {
					cancel()
					return
				}
			}
		}
	}()
	n := accountCount(r.Accounts[1])
	timeouts := 0
	for _, q := range paper {
		if (mode == "screen" && q.Variant != 0) || (mode == "extend" && q.Variant == 0) {
			continue
		}
		idx := len(r.Pairs)
		p := pair{Family: q.Family, Variant: q.Variant}
		r.Pairs = append(r.Pairs, p)
		for j := range n {
			if ctx.Err() != nil || !m.check(ctx, r.ID) {
				r.Status = "cancelled"
				return
			}
			if r.Done >= r.Total || m.save(r, false) != nil {
				return
			}
			side := (idx + j + int(r.Seed%2)) % n
			a := m.execute(ctx, r, q, side)
			r.Pairs[idx].Sides[side] = a
			if ctx.Err() != nil {
				r.Status = "cancelled"
				return
			}
			// A slow puzzle is missing evidence. Don't retry it, and stop
			// after a second timeout rather than loading a degraded path.
			if a.Status == "timeout" {
				timeouts++
				if timeouts == 1 {
					continue
				}
			}
			if a.Status != "completed" {
				r.Status = "stopped"
				return
			}
		}
	}
	r.Status = "completed"
}
