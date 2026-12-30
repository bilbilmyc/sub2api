// Package videotask stores bounded video answers, never request bodies, keys or signed sources.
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
	// Execution never survives a process crash. Don't queue or replay a possibly
	// billed inference. Give a timed-out worker a grace period for publishing.
	if r.Status == Processing && time.Now().Unix() > r.CreatedAt+int64((Timeout+time.Minute)/time.Second) {
		r.Status = Failed
		r.CompletedAt = r.CreatedAt + int64(Timeout/time.Second)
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

// Lease is held only by the request that won SET NX. CAS prevents a late
// worker from resurrecting an expired record or overwriting a new generation.
type Lease struct {
	store   Store
	key     string
	initial []byte
	record  record
}

func (s Store) Start(ctx context.Context, owner Owner, idem string, body []byte) (Task, *Lease, error) {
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
	created, err := s.Redis.SetNX(ctx, storageKey, raw, Lifetime).Result()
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
	return rec.Task, &Lease{s, storageKey, raw, rec}, nil
}

var publish = redis.NewScript(`
local prev = redis.call('GET', KEYS[1])
if prev == ARGV[2] then return 1 end
if prev ~= ARGV[1] then return 0 end
redis.call('SET', KEYS[1], ARGV[2], 'KEEPTTL')
return 1`)

func (l *Lease) Finish(ctx context.Context, result *Result, failure *Failure) error {
	r := l.record
	r.CompletedAt = time.Now().Unix()
	r.Status = Completed
	if failure != nil {
		r.Status = Failed
		result = nil
	}
	r.Result, r.Error = result, failure
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	ok, err := publish.Run(ctx, l.store.Redis, []string{l.key}, l.initial, raw).Int()
	if err != nil {
		return err
	}
	if ok != 1 {
		return ErrConflict
	}
	return nil
}
