package videotask

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const deploymentSecret = "test-secret-32-bytes-long-is-required"

func testQueue(t *testing.T, s Store) *Queue {
	t.Helper()
	q, err := NewQueue(s, deploymentSecret)
	require.NoError(t, err)
	return q
}

func TestQueueFairEncryptedDurable(t *testing.T) {
	s, db := testStore(t)
	ctx := t.Context()
	q := testQueue(t, s)
	a, b := Owner{1, 2, 3}, Owner{4, 5, 6}
	require.NoError(t, s.SetLimit(ctx, "global", 0, 1))
	require.NoError(t, s.SetLimit(ctx, "group", 0, 1))
	_, active, err := s.StartVideo(ctx, a, "", nil, Info{Sync: true})
	require.NoError(t, err)
	add := func(o Owner, id string) Task {
		task, l, e := q.Submit(ctx, o, id, []byte(id), Info{Source: "public"}, []byte("signed.mp4?secret="+id))
		require.NoError(t, e)
		require.Nil(t, l)
		require.Equal(t, Queued, task.Status)
		return task
	}
	first := add(a, "one")
	require.Equal(t, first, add(a, "one"))
	_, _, err = q.Submit(ctx, a, "one", []byte("changed"), Info{}, []byte("x"))
	require.ErrorIs(t, err, ErrConflict)
	second := add(a, "two")
	other := add(b, "other")
	require.Equal(t, int64(3), s.Redis.LLen(ctx, queueKey).Val())
	_, err = s.Get(ctx, b, first.ID)
	require.ErrorIs(t, err, ErrNotFound)
	for _, name := range db.Keys() {
		if db.Type(name) == "string" {
			data, e := db.Get(name)
			require.NoError(t, e)
			require.NotContains(t, data, "signed.mp4")
		}
	}
	report, err := s.Report(ctx)
	require.NoError(t, err)
	require.Len(t, report.Tasks, 4)
	require.NoError(t, s.SetLimit(ctx, "global", 0, 2))
	// A new instance can resume URL tasks. Another group can run first.
	q = testQueue(t, s)
	take := func(task Task, label string) {
		j, e := q.Claim(ctx)
		require.NoError(t, e)
		require.NotNil(t, j)
		require.Equal(t, task.ID, j.ID)
		require.Equal(t, "signed.mp4?secret="+label, string(j.Payload))
		current, e := s.Get(ctx, j.Owner, j.ID)
		require.NoError(t, e)
		require.Equal(t, Processing, current.Status)
		require.Positive(t, current.StartedAt)
		require.NoError(t, j.Lease.Finish(ctx, &Result{Text: "answer"}, nil))
	}
	take(other, "other")
	j, err := q.Claim(ctx)
	require.NoError(t, err)
	require.Nil(t, j)
	require.NoError(t, active.Finish(ctx, nil, nil))
	take(first, "one")
	take(second, "two")
	require.Zero(t, s.Redis.LLen(ctx, queueKey).Val())
	require.Zero(t, s.Redis.ZCard(ctx, activeKey).Val())
	for _, name := range db.Keys() {
		require.False(t, strings.HasPrefix(name, payloadPrefix))
	}
}

func TestVideoQueueAtomicClaimAndPinning(t *testing.T) {
	s, _ := testStore(t)
	q := testQueue(t, s)
	ctx := context.Background()
	o := Owner{1, 2, 3}
	require.NoError(t, s.SetLimit(ctx, "keys", 2, 1))
	_, l, err := s.Start(ctx, o, "", nil)
	require.NoError(t, err)
	queued, _, err := q.Submit(ctx, o, "file", nil, Info{Source: "file"}, []byte("file"))
	require.NoError(t, err)
	require.NoError(t, l.Finish(ctx, nil, nil))
	other, err := testQueue(t, s).Claim(ctx)
	require.NoError(t, err)
	require.Nil(t, other)
	var workers sync.WaitGroup
	var executions atomic.Int32
	for range 16 {
		workers.Go(func() {
			j, e := q.Claim(ctx)
			if e != nil {
				t.Error(e)
				return
			}
			if j != nil {
				executions.Add(1)
				if j.ID != queued.ID {
					t.Error("wrong ID")
				}
				if err := j.Lease.Finish(ctx, nil, nil); err != nil {
					t.Error(err)
				}
			}
		})
	}
	workers.Wait()
	require.Equal(t, int32(1), executions.Load())
}

func TestQueueOverflowAndExpiry(t *testing.T) {
	s, db := testStore(t)
	q := testQueue(t, s)
	ctx := t.Context()
	o := Owner{1, 2, 3}
	require.NoError(t, s.SetLimit(ctx, "keys", 2, 1))
	_, l, err := s.Start(ctx, o, "", nil)
	require.NoError(t, err)
	for range maxKeyQueued {
		task, _, e := q.Submit(ctx, o, "", nil, Info{}, []byte("x"))
		require.NoError(t, e)
		require.Equal(t, Queued, task.Status)
	}
	_, _, err = q.Submit(ctx, o, "overflow", nil, Info{}, []byte("x"))
	require.ErrorIs(t, err, ErrQueueFull)
	require.NoError(t, l.Finish(ctx, nil, nil))
	db.FastForward(QueueTimeout + time.Minute)
	j, err := q.Claim(ctx)
	require.NoError(t, err)
	require.Nil(t, j)
	require.Zero(t, s.Redis.LLen(ctx, queueKey).Val())
}

func TestQueueRejectsTamperingWithoutHoldingSlots(t *testing.T) {
	s, db := testStore(t)
	ctx := t.Context()
	q := testQueue(t, s)
	o := Owner{1, 2, 3}
	require.NoError(t, s.SetLimit(ctx, "keys", 2, 1))
	_, l, err := s.Start(ctx, o, "", nil)
	require.NoError(t, err)
	task, _, err := q.Submit(ctx, o, "tamper", nil, Info{Source: "public"}, []byte("private"))
	require.NoError(t, err)
	for _, k := range db.Keys() {
		if strings.HasPrefix(k, payloadPrefix) {
			require.NoError(t, db.Set(k, "unreadable"))
		}
	}
	require.NoError(t, l.Finish(ctx, nil, nil))
	j, err := q.Claim(ctx)
	require.Error(t, err)
	require.Nil(t, j)
	got, err := s.Get(ctx, o, task.ID)
	require.NoError(t, err)
	require.Equal(t, Failed, got.Status)
	require.Equal(t, "queue_unavailable", got.Error.Code)
	require.Zero(t, s.Redis.ZCard(ctx, activeKey).Val())
}
