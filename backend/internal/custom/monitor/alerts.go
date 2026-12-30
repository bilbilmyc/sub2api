package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/server/drain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const (
	rulesKey = prefix + "rules"
	stateKey = prefix + "alerts"
)

type rules struct {
	Full      bool  `json:"full"`
	Notify    bool  `json:"notify"`
	Minimum   int   `json:"minimum"`
	Success   int   `json:"success"`
	Switch    int   `json:"switch"`
	Limit     int   `json:"limit"`
	Streak    int   `json:"streak"`
	Queue     int   `json:"queue"`
	Offline   bool  `json:"offline"`
	MuteUntil int64 `json:"mute_until"`
}

func (r rules) valid(now time.Time) bool {
	return r.Minimum >= 1 &&
		r.Minimum <= maxRows &&
		r.Success >= 0 &&
		r.Success <= 100 &&
		r.Switch >= 0 &&
		r.Switch <= 100 &&
		r.Limit >= 0 &&
		r.Limit <= 100 &&
		r.Streak >= 0 &&
		r.Streak <= 1000 &&
		r.Queue >= 0 &&
		r.Queue <= 1800 &&
		r.MuteUntil >= 0 &&
		r.MuteUntil <= now.Add(24*time.Hour).UnixMilli()
}

func (m *monitor) rules(ctx context.Context) (rules, error) {
	raw, err := m.db.Get(ctx, rulesKey).Bytes()
	if err == redis.Nil {
		return rules{Minimum: 50, Success: 95, Switch: 20, Limit: 10, Streak: 5, Queue: 120, Offline: true, Full: true}, nil
	}
	if err != nil {
		return rules{}, err
	}
	var r rules
	err = json.Unmarshal(raw, &r)
	return r, err
}

type event struct {
	Kind      string `json:"kind"`
	Group     int64  `json:"group,omitempty"`
	Account   int64  `json:"account,omitempty"`
	Value     int    `json:"value"`
	Total     int    `json:"total"`
	At        int64  `json:"at"`
	Recovered bool   `json:"recovered"`
	Delivery  string `json:"delivery"`
}

type alertState struct {
	Active  map[string]event `json:"active"`
	Since   map[int64]int64  `json:"since"`
	History []event          `json:"history"`
	Checked int64            `json:"checked"`
}

func (m *monitor) alerts(ctx context.Context) (alertState, error) {
	state := alertState{Active: map[string]event{}, Since: map[int64]int64{}, History: []event{}}
	raw, err := m.db.Get(ctx, stateKey).Bytes()
	if err == redis.Nil {
		return state, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &state)
	}
	return state, err
}

// Absence of traffic is not a recovery. Expire stale observations silently,
// and require positive evidence for a recovery notification.
func (s *alertState) evaluate(r rules, rep report, groups map[int64]*service.GroupAvailability) []event {
	now := rep.Now
	s.Checked = now
	changes := []event{}
	disabled := map[string]bool{"success": r.Success == 0, "limit": r.Limit == 0, "switch": r.Switch == 0, "queue": r.Queue == 0, "offline": !r.Offline, "full": !r.Full, "streak": r.Streak == 0}
	for k, prev := range s.Active {
		if disabled[prev.Kind] || now-prev.At > (15*time.Minute).Milliseconds() {
			delete(s.Active, k)
		}
	}
	check := func(e event, level int, bad bool) {
		key := fmt.Sprintf("%s:%d:%d", e.Kind, e.Group, e.Account)
		_, was := s.Active[key]
		if level == 0 {
			delete(s.Active, key)
			return
		}
		e.At = now
		if bad {
			s.Active[key] = e
		} else {
			delete(s.Active, key)
		}
		if was != bad {
			e.Recovered = !bad
			changes = append(changes, e)
		}
	}
	rates := func(gid int64, v *stats) {
		if v.Total < r.Minimum {
			return
		}
		check(event{Kind: "success", Group: gid, Value: v.OK, Total: v.Total}, r.Success, v.OK*100 < r.Success*v.Total)
		check(event{Kind: "limit", Group: gid, Value: v.Limited, Total: v.Total}, r.Limit, v.Limited*100 > r.Limit*v.Total)
		check(event{Kind: "switch", Group: gid, Value: v.Switched, Total: v.Total}, r.Switch, v.Switched*100 > r.Switch*v.Total)
	}
	if r.Full {
		check(event{Kind: "full", Value: rep.Summary.Rejected}, 1, rep.Summary.Rejected > 0)
	}
	rates(0, &rep.Summary)
	for id, g := range rep.Groups {
		rates(id, g)
	}
	for id, a := range rep.Accounts {
		if a.Total > 0 && (a.Streak >= r.Streak || a.Streak < a.Total) {
			check(event{Kind: "streak", Account: id, Value: a.Streak}, r.Streak, a.Streak >= r.Streak)
		}
	}
	var wait int64
	for _, d := range rep.Live {
		if d.Stage == "queued" {
			wait = max(wait, (now-d.Start)/1000)
		}
	}
	check(event{Kind: "queue", Value: int(wait)}, r.Queue, wait >= int64(r.Queue))
	if !r.Offline {
		clear(s.Since)
	}
	for id, g := range groups {
		if !r.Offline || g == nil || g.TotalAccounts == 0 {
			continue
		}
		if g.AvailableCount > 0 {
			delete(s.Since, id)
		} else {
			if s.Since[id] == 0 {
				s.Since[id] = now
			}
			if now-s.Since[id] < 60000 {
				continue
			}
		}
		check(event{Kind: "offline", Group: id, Value: int(g.AvailableCount)}, 1, g.AvailableCount == 0)
	}
	if groups != nil {
		for id := range s.Since {
			if groups[id] == nil {
				delete(s.Since, id)
			}
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		a, b := changes[i], changes[j]
		if a.Group != b.Group {
			return a.Group < b.Group
		}
		if a.Account != b.Account {
			return a.Account < b.Account
		}
		return a.Kind < b.Kind
	})
	return changes
}

func (m *monitor) evaluate(ctx context.Context) error {
	// Lease covers the whole bounded evaluation, including delivery.
	ok, err := m.db.SetNX(ctx, prefix+"evaluation", m.node, 25*time.Second).Result()
	if err != nil || !ok {
		return err
	}
	r, err := m.rules(ctx)
	if err != nil {
		return err
	}
	state, err := m.alerts(ctx)
	if err != nil {
		return err
	}
	data, err := m.read(ctx)
	if err != nil {
		return err
	}
	var groups map[int64]*service.GroupAvailability
	if r.Offline && m.ops != nil {
		lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, groups, _, _, err = m.ops.GetAccountAvailabilityStats(lookup, "", nil)
		cancel()
		if err != nil {
			groups = nil
			clear(state.Since)
		}
	}
	changes := state.evaluate(r, data.report(5, 0), groups)
	if len(changes) > 0 {
		result := "local"
		switch {
		case r.MuteUntil > data.at.UnixMilli():
			result = "muted"
		case r.Notify:
			result = "failed"
			if f, err := m.destination(ctx); err == nil && f != nil && f.send(ctx, time.Now(), changes) {
				result = "sent"
			}
		}
		for i := range changes {
			changes[i].Delivery = result
		}
		state.History = append(changes, state.History...)
		if len(state.History) > 100 {
			state.History = state.History[:100]
		}
	}
	buf, _ := json.Marshal(state)
	return m.db.Set(ctx, stateKey, buf, 7*24*time.Hour).Err()
}

func (m *monitor) runAlerts(parent context.Context) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-parent.Done():
			return
		case <-tick.C:
		}
		if drain.Draining() {
			return
		}
		m.refreshSwitch(parent)
		if !m.enabled() {
			continue
		}
		ctx, cancel := context.WithTimeout(parent, 12*time.Second)
		_ = m.evaluate(ctx)
		cancel()
	}
}
