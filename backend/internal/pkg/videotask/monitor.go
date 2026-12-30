package videotask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	limitsKey     = "video:ops:v1:limits"
	indexKey      = "video:ops:v1:recent"
	activeKey     = "video:ops:v1:active"
	detailPrefix  = "video:ops:v1:detail:"
	MaxConcurrent = 32
	DefaultGroup  = 16
	DefaultKey    = 8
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

// Sampling is a numeric snapshot of the last batch, never a URL or frame.
type Sampling struct {
	Start        float64 `json:"start_seconds"`
	End          float64 `json:"end_seconds"`
	RequestedFPS float64 `json:"requested_fps"`
	FPS          float64 `json:"fps"`
	Planned      int     `json:"planned"`
	Count        int     `json:"count"`
	Total        int     `json:"total"`
	Batch        int     `json:"batch"`
}

type Entry struct {
	ErrorDetail *ErrorDetail `json:"error_detail,omitempty"`
	Sampling    *Sampling    `json:"sampling,omitempty"`
	ID          string       `json:"task_id"`
	GroupID     int64        `json:"group_id"`
	KeyID       int64        `json:"key_id"`
	Mode        string       `json:"mode"`
	Model       string       `json:"model"`
	Source      string       `json:"source"`
	Status      string       `json:"status"`
	Stage       string       `json:"stage"`
	Bytes       int64        `json:"bytes"`
	Tokens      int64        `json:"tokens"`
	Cost        *float64     `json:"cost"`
	Started     int64        `json:"started_ms"`
	Running     int64        `json:"running_ms,omitempty"`
	Finished    int64        `json:"finished_ms,omitempty"`
	Error       string       `json:"error,omitempty"`
	HTTP        int64        `json:"http_status,omitempty"`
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
	limits := Limits{MaxConcurrent, DefaultGroup, DefaultKey, map[int64]int{}, map[int64]int{}}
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

// Check idempotency before charging capacity or appending to the FIFO.
var admit = redis.NewScript(`
local sync=ARGV[7]=='sync'
if not sync and redis.call('EXISTS',KEYS[4])==1 then return 0 end
` + capacityLua + `
local g,k=ARGV[8],ARGV[9]
local code=capacity(g,k)
local status,stage,raw='processing','accepted',ARGV[12]
local token=ARGV[11]
if not sync and ARGV[6]~='' then
 local first,n,bytes,byGroup,byKey=waiting()
 if code<0 or first then
  if n>=tonumber(ARGV[21]) or (byGroup[g] or 0)>=tonumber(ARGV[22]) or (byKey[k] or 0)>=tonumber(ARGV[23]) or bytes+#ARGV[19]>tonumber(ARGV[24]) then return -4 end
  code=2
  status,stage,raw='queued','queued',ARGV[18]
  redis.call('SET',ARGV[5]..token,ARGV[19],'PX',ARGV[20])
  redis.call('RPUSH',KEYS[3],token)
  redis.call('PEXPIRE',KEYS[3],ARGV[20])
 end
end
if code<0 then return code end
if not sync then redis.call('SET',KEYS[4],raw,'PX',ARGV[10]) end
if code==1 then
 redis.call('ZADD',KEYS[1],now+tonumber(ARGV[13]),token)
 redis.call('PEXPIRE',KEYS[1],ARGV[13])
end
redis.call('HSET',KEYS[5],'task_id',ARGV[14],'mode',ARGV[7],'group_id',g,'key_id',k,
 'started_ms',ARGV[1],'model',ARGV[15],'source',ARGV[16],'stage',stage,'status',status)
redis.call('PEXPIRE',KEYS[5],ARGV[10])
redis.call('ZADD',KEYS[6],now,token)
redis.call('ZREMRANGEBYRANK',KEYS[6],0,-tonumber(ARGV[17])-1)
redis.call('PEXPIRE',KEYS[6],ARGV[10])
return code`)

func (l *Lease) admit(ctx context.Context, owner Owner, info Info, now time.Time, queue *Queue, payload []byte) (bool, error) {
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
	var queued, envelope []byte
	var worker string
	if queue != nil {
		worker = queue.worker
		target := "any"
		if info.Source == "file" {
			target = worker
		}
		token += fmt.Sprintf(":%d:%s:%s:%d", owner.UserID, l.record.ID, target, len(payload)+queue.aead.Overhead())
		pending := l.record
		pending.Status = Queued
		var err error
		queued, err = json.Marshal(pending)
		if err != nil {
			return false, err
		}
		envelope = queue.aead.Seal(nil, nil, payload, []byte(token)) // #nosec G407 -- NewGCMWithRandomNonce generates and prepends a fresh nonce internally.
	}
	l.tracker = &Tracker{store: l.store, token: token}
	l.sync = info.Sync
	args := append(l.store.capacityArgs(now, worker), mode, owner.GroupID, owner.KeyID, Lifetime.Milliseconds(), token, l.initial,
		(Timeout + time.Minute).Milliseconds(), l.record.ID, info.Model, info.Source, HistoryLimit, queued, envelope, QueueTimeout.Milliseconds(), maxQueued, maxGroupQueued, maxKeyQueued, maxQueuedBytes)
	code, err := admit.Run(ctx, l.store.Redis, []string{activeKey, limitsKey, queueKey, l.key, detailPrefix + token, indexKey}, args...).Int()
	if err != nil {
		return false, err
	}
	switch code {
	case 0:
		return false, nil
	case 1:
		return true, nil
	case 2:
		l.record.Status = Queued
		return true, nil
	case -4:
		return false, ErrQueueFull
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
	trace     errorTrace
	diagnosis atomic.Pointer[Failure]
	store     Store
	token     string
}
type trackerKey struct{}
type taskIDKey struct{}

func TaskID(ctx context.Context) string {
	id, _ := ctx.Value(taskIDKey{}).(string)
	return id
}

func (l *Lease) Context(ctx context.Context) context.Context {
	ctx = context.WithValue(context.WithValue(ctx, taskIDKey{}, l.record.ID), trackerKey{}, l.tracker)
	if l.sync {
		BeginAttempt(ctx, 0)
	}
	return ctx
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

// Diagnose accepts only a locally constructed, sanitized video failure. Keep
// the diagnosis in-process until the normal atomic result publication.
func Diagnose(ctx context.Context, status int, code string) {
	if t := Tracking(ctx); t != nil && code != "" {
		t.diagnosis.Store(&Failure{Code: code, HTTPStatus: status})
	}
}

func RecordSampling(ctx context.Context, sample Sampling) {
	if t := Tracking(ctx); t != nil {
		if raw, err := json.Marshal(sample); err == nil {
			t.update("stage", "sampling", "sampling", string(raw))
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
	return s.report(ctx, true)
}

// Live skips the history index for frequent dashboard refreshes.
func (s Store) Live(ctx context.Context) (Report, error) {
	return s.report(ctx, false)
}

func (s Store) report(ctx context.Context, history bool) (Report, error) {
	limits, err := s.Limits(ctx)
	if err != nil {
		return Report{}, err
	}
	now := time.Now()
	report := Report{Limits: limits, Now: now.UnixMilli(), Tasks: []Entry{}}
	p := s.Redis.Pipeline()
	live := p.ZRangeByScore(ctx, activeKey, &redis.ZRangeBy{Min: fmt.Sprint(now.UnixMilli() + 1), Max: "+inf"})
	pending := p.LRange(ctx, queueKey, 0, maxQueued-1)
	var recent *redis.StringSliceCmd
	if history {
		recent = p.ZRevRangeByScore(ctx, indexKey, &redis.ZRangeBy{Max: "+inf", Min: fmt.Sprint(now.Add(-Lifetime).UnixMilli()), Count: HistoryLimit})
	}
	if _, err = p.Exec(ctx); err != nil {
		return Report{}, err
	}
	seen := map[string]bool{}
	var rows []*redis.MapStringStringCmd
	ids := append(live.Val(), pending.Val()...)
	if recent != nil {
		ids = append(ids, recent.Val()...)
	}
	for _, id := range ids {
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
			Bytes: value("bytes"), Tokens: value("tokens"), Started: value("started_ms"), Running: value("running_ms"), Finished: value("finished_ms"),
			Error: m["error"], HTTP: value("http_status")}
		if raw := m["error_detail"]; item.Status == Failed && raw != "" {
			var detail ErrorDetail
			if json.Unmarshal([]byte(raw), &detail) == nil {
				item.ErrorDetail = &detail
			}
		}
		if raw := m["sampling"]; raw != "" {
			var sample Sampling
			if json.Unmarshal([]byte(raw), &sample) == nil {
				item.Sampling = &sample
			}
		}
		if cost, err := strconv.ParseFloat(m["cost"], 64); err == nil {
			item.Cost = &cost
		}
		if item.Status == Queued && report.Now-item.Started >= QueueTimeout.Milliseconds() {
			item.Status, item.Error, item.HTTP = Failed, "queue_timeout", 504
			item.Finished = item.Started + QueueTimeout.Milliseconds()
		}
		began := item.Running
		if began == 0 {
			began = item.Started
		}
		if item.Status == Processing && report.Now-began >= (Timeout+time.Minute).Milliseconds() {
			item.Status, item.Error, item.HTTP = Failed, "execution_interrupted", 504
			item.Finished = began + Timeout.Milliseconds()
		}
		report.Tasks = append(report.Tasks, item)
	}
	return report, nil
}

func IsCapacity(err error) bool {
	return errors.Is(err, ErrCapacity) || errors.Is(err, ErrGroupCapacity) || errors.Is(err, ErrKeyCapacity)
}
