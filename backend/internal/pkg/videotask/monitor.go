package videotask

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	limitsKey     = "video:ops:v1:limits"
	indexKey      = "video:ops:v1:recent"
	activeKey     = "video:ops:v1:active"
	detailPrefix  = "video:ops:v1:detail:"
	MaxConcurrent = 8
	HistoryLimit  = 1000
)

var (
	ErrCapacity      = errors.New("video_task_capacity")
	ErrGroupCapacity = errors.New("video_group_capacity")
	ErrKeyCapacity   = errors.New("video_key_capacity")
	ErrInvalidLimit  = errors.New("invalid video concurrency limit")
	safeModel        = regexp.MustCompile("^[A-Za-z0-9_.:/-]{1,96}$")
)

type Info struct {
	Model  string
	Source string
	Sync   bool
}

type Limits struct {
	Global int           `json:"global"`
	Group  int           `json:"group"`
	Key    int           `json:"key"`
	Groups map[int64]int `json:"groups"`
	Keys   map[int64]int `json:"keys"`
}
type Entry struct {
	ID       string   `json:"task_id"`
	GroupID  int64    `json:"group_id"`
	KeyID    int64    `json:"key_id"`
	Mode     string   `json:"mode"`
	Model    string   `json:"model"`
	Source   string   `json:"source"`
	Status   string   `json:"status"`
	Stage    string   `json:"stage"`
	Bytes    int64    `json:"bytes"`
	Tokens   int64    `json:"tokens"`
	Cost     *float64 `json:"cost"`
	Started  int64    `json:"started_ms"`
	Finished int64    `json:"finished_ms,omitempty"`
	Error    string   `json:"error,omitempty"`
	HTTP     int64    `json:"http_status,omitempty"`
}
type Report struct {
	Limits Limits  `json:"limits"`
	Tasks  []Entry `json:"tasks"`
	Now    int64   `json:"now_ms"`
}

// The small policy hash is persistent. A single-field change cannot overwrite
// another administrator's edits. Zero removes only an explicit override.
func (s Store) SetLimit(ctx context.Context, scope string, id int64, n int) error {
	if n < 0 || n > MaxConcurrent || id < 0 {
		return ErrInvalidLimit
	}
	switch scope {
	case "global", "group", "key":
		if id != 0 || n == 0 {
			return ErrInvalidLimit
		}
	case "groups", "keys":
		if id <= 0 {
			return ErrInvalidLimit
		}
		scope += ":" + strconv.FormatInt(id, 10)
	default:
		return ErrInvalidLimit
	}
	if n == 0 {
		return s.Redis.HDel(ctx, limitsKey, scope).Err()
	}
	return s.Redis.HSet(ctx, limitsKey, scope, n).Err()
}

func (s Store) Limits(ctx context.Context) (Limits, error) {
	limits := Limits{MaxConcurrent, 2, 2, map[int64]int{}, map[int64]int{}}
	entries, err := s.Redis.HGetAll(ctx, limitsKey).Result()
	if err != nil {
		return limits, err
	}
	for k, raw := range entries {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > MaxConcurrent {
			return limits, ErrInvalidLimit
		}
		var id int64
		switch k {
		case "global":
			limits.Global = n
		case "group":
			limits.Group = n
		case "key":
			limits.Key = n
		default:
			if _, err := fmt.Sscanf(k, "groups:%d", &id); err == nil && id > 0 {
				limits.Groups[id] = n
				continue
			}
			if _, err := fmt.Sscanf(k, "keys:%d", &id); err == nil && id > 0 {
				limits.Keys[id] = n
				continue
			}
			return limits, ErrInvalidLimit
		}
	}
	return limits, nil
}

// Test for an existing idempotency record BEFORE checking capacity. Create
// the task, charge all three scopes and index only sanitized metadata in one
// transaction. Generation IDs keep late completions from releasing new slots.
var admit = redis.NewScript(`
local sync = ARGV[1] == 'sync'
if not sync and redis.call('EXISTS', KEYS[1]) == 1 then return 0 end
local gid,kid = ARGV[2],ARGV[3]
local function limit(k,def)
    return tonumber(redis.call('HGET',KEYS[2],k) or def)
end
local now=tonumber(ARGV[4])
redis.call('ZREMRANGEBYSCORE',KEYS[3],'-inf',now)
local members=redis.call('ZRANGE',KEYS[3],0,-1)
local g,k=0,0
for _,entry in ipairs(members) do
    local group,key=string.match(entry,'^(%d+):(%d+):')
    if group == gid then g=g+1 end
    if key == kid then k=k+1 end
end
if #members >= math.min(limit('global',ARGV[12]),tonumber(ARGV[12])) then return -1 end
if g >= limit('groups:'..gid,limit('group',2)) then return -2 end
if k >= limit('keys:'..kid,limit('key',2)) then return -3 end
local ttl = tonumber(ARGV[5])
local id=ARGV[6]
if not sync then redis.call('SET',KEYS[1],ARGV[7],'PX',ttl) end
redis.call('ZADD',KEYS[3],now+tonumber(ARGV[8]),id)
redis.call('PEXPIRE',KEYS[3],tonumber(ARGV[8]))
redis.call('HSET',KEYS[4],'task_id',ARGV[9],'mode',ARGV[1],'group_id',gid,'key_id',kid,
    'started_ms',ARGV[4],'model',ARGV[10],'source',ARGV[11],'stage','accepted','status','processing')
redis.call('PEXPIRE',KEYS[4],ttl)
redis.call('ZADD',KEYS[5],now,id)
redis.call('ZREMRANGEBYRANK',KEYS[5],0,-tonumber(ARGV[13])-1)
redis.call('PEXPIRE',KEYS[5],ttl)
return 1`)

func (l *Lease) admit(ctx context.Context, owner Owner, info Info, now time.Time) (bool, error) {
	if owner.GroupID <= 0 || owner.KeyID <= 0 || owner.UserID <= 0 {
		return false, ErrNotFound
	}
	mode := "async"
	if info.Sync {
		mode = "sync"
	}
	if !safeModel.MatchString(info.Model) {
		info.Model = ""
	}
	switch info.Source {
	case "public", "signed", "private", "file":
	default:
		info.Source = "file"
	}
	token := fmt.Sprintf("%d:%d:%s", owner.GroupID, owner.KeyID, l.record.Generation)
	l.tracker = &Tracker{store: l.store, token: token}
	l.sync = info.Sync
	code, err := admit.Run(ctx, l.store.Redis, []string{l.key, limitsKey, activeKey, detailPrefix + token, indexKey},
		mode, owner.GroupID, owner.KeyID, now.UnixMilli(), Lifetime.Milliseconds(), token, l.initial,
		(Timeout + time.Minute).Milliseconds(), l.record.ID, info.Model, info.Source, MaxConcurrent, HistoryLimit).Int()
	if err != nil {
		return false, err
	}
	switch code {
	case 0:
		return false, nil
	case 1:
		return true, nil
	case -1:
		return false, ErrCapacity
	case -2:
		return false, ErrGroupCapacity
	case -3:
		return false, ErrKeyCapacity
	}
	return false, ErrConflict
}

// Tracker is internal request context only. It carries neither the video URL
// nor credentials and can outlive inference while the normal billing worker runs.
type Tracker struct {
	store Store
	token string
}
type trackerKey struct{}

func (l *Lease) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, trackerKey{}, l.tracker)
}
func Tracking(ctx context.Context) *Tracker {
	if ctx == nil {
		return nil
	}
	t, _ := ctx.Value(trackerKey{}).(*Tracker)
	return t
}

var updateDetail = redis.NewScript(`
if redis.call('EXISTS',KEYS[1]) == 0 then return 0 end
if ARGV[1]=='stage' and redis.call('HGET',KEYS[1],'status')~='processing' then return 0 end
return redis.call('HSET',KEYS[1],unpack(ARGV))`)

func (t *Tracker) update(args ...any) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// Best effort: a monitoring outage must not cause a second inference.
	_ = updateDetail.Run(ctx, t.store.Redis, []string{detailPrefix + t.token}, args...).Err()
}
func Stage(ctx context.Context, stage string, size int64) {
	if t := Tracking(ctx); t != nil {
		if size > 0 {
			t.update("stage", stage, "bytes", size)
		} else {
			t.update("stage", stage)
		}
	}
}
func (t *Tracker) Billed(tokens int, cost float64) {
	if t != nil {
		t.update("tokens", tokens, "cost", cost)
	}
}

// No SCAN, no task result bodies. Read a bounded index and include any
// still-active tasks that have aged out of the latest history window.
func (s Store) Report(ctx context.Context) (Report, error) {
	limits, err := s.Limits(ctx)
	if err != nil {
		return Report{}, err
	}
	now := time.Now()
	report := Report{Limits: limits, Now: now.UnixMilli(), Tasks: []Entry{}}
	p := s.Redis.Pipeline()
	live := p.ZRangeByScore(ctx, activeKey, &redis.ZRangeBy{Min: fmt.Sprint(now.UnixMilli() + 1), Max: "+inf"})
	recent := p.ZRevRangeByScore(ctx, indexKey, &redis.ZRangeBy{Max: "+inf", Min: fmt.Sprint(now.Add(-Lifetime).UnixMilli()), Count: HistoryLimit})
	if _, err = p.Exec(ctx); err != nil {
		return Report{}, err
	}
	seen := map[string]bool{}
	var rows []*redis.MapStringStringCmd
	for _, id := range append(live.Val(), recent.Val()...) {
		if seen[id] {
			continue
		}
		seen[id] = true
		rows = append(rows, p.HGetAll(ctx, detailPrefix+id))
	}
	if len(rows) == 0 {
		return report, nil
	}
	if _, err = p.Exec(ctx); err != nil {
		return Report{}, err
	}
	for _, cmd := range rows {
		m := cmd.Val()
		if len(m) == 0 {
			continue
		}
		value := func(field string) int64 { v, _ := strconv.ParseInt(m[field], 10, 64); return v }
		item := Entry{ID: m["task_id"], GroupID: value("group_id"), KeyID: value("key_id"), Mode: m["mode"],
			Model: m["model"], Source: m["source"], Status: m["status"], Stage: m["stage"],
			Bytes: value("bytes"), Tokens: value("tokens"), Started: value("started_ms"), Finished: value("finished_ms"),
			Error: m["error"], HTTP: value("http_status")}
		if cost, err := strconv.ParseFloat(m["cost"], 64); err == nil {
			item.Cost = &cost
		}
		if item.Status == Processing && report.Now-item.Started >= (Timeout+time.Minute).Milliseconds() {
			item.Status, item.Error, item.HTTP = Failed, "execution_interrupted", 504
			item.Finished = item.Started + Timeout.Milliseconds()
		}
		report.Tasks = append(report.Tasks, item)
	}
	return report, nil
}

func IsCapacity(err error) bool {
	return errors.Is(err, ErrCapacity) || errors.Is(err, ErrGroupCapacity) || errors.Is(err, ErrKeyCapacity)
}
