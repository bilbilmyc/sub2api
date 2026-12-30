// Package videotask keeps results separate from short-lived, encrypted queue payloads.
package videotask

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	Lifetime   = 24 * time.Hour
	Timeout    = 15 * time.Minute
	Queued     = "queued"
	Processing = "processing"
	Completed  = "completed"
	Failed     = "failed"
)

var (
	ErrConflict = errors.New("idempotency key already used with a different request")
	ErrNotFound = errors.New("video task not found")
	validID     = regexp.MustCompile("^vt_[0-9a-f]{32}$")
)

// Owner is always derived from the authenticated key. A group move must not carry
// access to results obtained with the old group's private bucket permissions.
type Owner struct{ UserID, KeyID, GroupID int64 }

type Task struct {
	ID          string   `json:"task_id"`
	Status      string   `json:"status"`
	CreatedAt   int64    `json:"created_at"`
	StartedAt   int64    `json:"started_at,omitempty"`
	ExpiresAt   int64    `json:"expires_at"`
	CompletedAt int64    `json:"completed_at,omitempty"`
	Result      *Result  `json:"result,omitempty"`
	Error       *Failure `json:"error,omitempty"`
}

type Failure struct {
	Code       string `json:"code"`
	HTTPStatus int    `json:"http_status"`
}

type record struct {
	Task
	Fingerprint string `json:"fingerprint"`
	Generation  string `json:"generation"`
}

type Store struct{ Redis *redis.Client }

func key(owner Owner, id string) string {
	return fmt.Sprintf("video:task:v1:%d:%d:%d:%s", owner.UserID, owner.KeyID, owner.GroupID, id)
}

func (s Store) load(ctx context.Context, storageKey string) (record, error) {
	var r record
	data, err := s.Redis.Get(ctx, storageKey).Bytes()
	if errors.Is(err, redis.Nil) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, err
	}
	if r.Status == Queued && time.Now().Unix() >= r.CreatedAt+int64(QueueTimeout/time.Second) {
		r.Status, r.CompletedAt = Failed, r.CreatedAt+int64(QueueTimeout/time.Second)
		r.Error = &Failure{"queue_timeout", 504}
	}
	started := r.StartedAt
	if started == 0 {
		started = r.CreatedAt
	}
	// Execution never survives a process crash. Don't replay a possibly
	// billed inference. Give a timed-out worker a grace period for publishing.
	if r.Status == Processing && time.Now().Unix() > started+int64((Timeout+time.Minute)/time.Second) {
		r.Status = Failed
		r.CompletedAt = started + int64(Timeout/time.Second)
		r.Error = &Failure{"execution_interrupted", 504}
	}
	return r, nil
}

func (s Store) Get(ctx context.Context, owner Owner, id string) (Task, error) {
	if !validID.MatchString(id) {
		return Task{}, ErrNotFound
	}
	r, err := s.load(ctx, key(owner, id))
	return r.Task, err
}

// A lease belongs to a single admitted execution. CAS prevents a late
// worker from resurrecting an expired record or overwriting a new generation.
type Lease struct {
	store   Store
	key     string
	initial []byte
	record  record
	tracker *Tracker
	sync    bool
}

func (s Store) Start(ctx context.Context, owner Owner, idem string, body []byte) (Task, *Lease, error) {
	return s.StartVideo(ctx, owner, idem, body, Info{})
}

func (s Store) StartVideo(ctx context.Context, owner Owner, idem string, body []byte, info Info) (Task, *Lease, error) {
	return s.start(ctx, owner, idem, body, info, nil, nil)
}

func (s Store) start(ctx context.Context, owner Owner, idem string, body []byte, info Info, queue *Queue, payload []byte) (Task, *Lease, error) {
	random := uuid.New()
	id := fmt.Sprintf("vt_%x", random[:])
	if idem != "" {
		digest := sha256.Sum256([]byte(key(owner, idem)))
		id = fmt.Sprintf("vt_%x", digest[:16])
	}
	now := time.Now()
	rec := record{
		Task:        Task{ID: id, Status: Processing, CreatedAt: now.Unix(), ExpiresAt: now.Add(Lifetime).Unix()},
		Fingerprint: fmt.Sprintf("%x", sha256.Sum256(body)), Generation: uuid.NewString(),
	}
	storageKey := key(owner, id)
	raw, err := json.Marshal(rec)
	if err != nil {
		return Task{}, nil, err
	}
	lease := &Lease{store: s, key: storageKey, initial: raw, record: rec}
	created, err := lease.admit(ctx, owner, info, now, queue, payload)
	if err != nil {
		return Task{}, nil, err
	}
	if !created {
		existing, err := s.load(ctx, storageKey)
		if err != nil {
			return Task{}, nil, err
		}
		if existing.Fingerprint != rec.Fingerprint {
			return Task{}, nil, ErrConflict
		}
		return existing.Task, nil, nil
	}
	if lease.record.Status == Queued {
		return lease.record.Task, nil, nil
	}
	return rec.Task, lease, nil
}

var publish = redis.NewScript(`
if ARGV[4] ~= '1' then
    local prev = redis.call('GET', KEYS[1])
    if prev ~= ARGV[2] and prev ~= ARGV[1] then return 0 end
    if prev == ARGV[1] then redis.call('SET', KEYS[1], ARGV[2], 'KEEPTTL') end
end
redis.call('ZREM',KEYS[2],ARGV[3])
if redis.call('HGET',KEYS[3],'status')=='processing' then
    redis.call('HSET',KEYS[3],'status',ARGV[5],'finished_ms',ARGV[6],'error',ARGV[7],'http_status',ARGV[8])
    if ARGV[5]=='failed' and ARGV[10]~='' then redis.call('HSET',KEYS[3],'error_detail',ARGV[10]) end
    if tonumber(ARGV[9])>0 then redis.call('HSETNX',KEYS[3],'tokens',ARGV[9]) end
end
return 1`)

func (l *Lease) Finish(ctx context.Context, result *Result, failure *Failure) error {
	r := l.record
	finished := time.Now()
	r.CompletedAt = finished.Unix()
	r.Status = Completed
	if failure != nil {
		r.Status = Failed
		if detail := l.tracker.diagnosis.Load(); detail != nil && detail.HTTPStatus == failure.HTTPStatus {
			failure = detail
		}
		result = nil
	}
	r.Result, r.Error = result, failure
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	code, httpStatus, tokens := "", 200, int64(0)
	adminDetail := ""
	if failure != nil {
		code, httpStatus = failure.Code, failure.HTTPStatus
		adminDetail = l.tracker.adminError()
	}
	if result != nil {
		tokens = result.Usage.Total
	}
	ok, err := publish.Run(ctx, l.store.Redis, []string{l.key, activeKey, detailPrefix + l.tracker.token}, l.initial, raw, l.tracker.token, l.sync, r.Status, finished.UnixMilli(), code, httpStatus, tokens, adminDetail).Int()
	if err != nil {
		return err
	}
	if ok != 1 {
		return ErrConflict
	}
	return nil
}
