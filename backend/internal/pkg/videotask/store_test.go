package videotask

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func testStore(t *testing.T) (Store, *miniredis.Miniredis) {
	db := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: db.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return Store{client}, db
}

func TestTaskAtomicSubmit(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	var calls atomic.Int32
	var wg sync.WaitGroup
	owner := Owner{1, 2, 3}
	body := []byte("signed-source")
	for range 12 {
		wg.Go(func() {
			_, l, err := s.Start(ctx, owner, "retry-secret", body)
			if err != nil {
				t.Error(err)
				return
			}
			if l != nil {
				calls.Add(1)
			}
		})
	}
	wg.Wait()
	require.Equal(t, int32(1), calls.Load())
	var records []string
	for _, k := range db.Keys() {
		if strings.HasPrefix(k, "video:task:v1:") {
			records = append(records, k)
		}
	}
	require.Len(t, records, 1)
	data, err := db.Get(records[0])
	require.NoError(t, err)
	require.NotContains(t, data, "signed-source")
	require.NotContains(t, data, "retry-secret")
	_, _, err = s.Start(ctx, owner, "retry-secret", []byte("changed"))
	require.ErrorIs(t, err, ErrConflict)
}

func TestTaskExpiryOwnershipAndLatePublish(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	owner := Owner{1, 2, 3}
	initial, l, err := s.Start(ctx, owner, "batch", nil)
	require.NoError(t, err)
	for _, other := range []Owner{{4, 2, 3}, {1, 4, 3}, {1, 2, 4}} {
		_, err = s.Get(ctx, other, initial.ID)
		require.ErrorIs(t, err, ErrNotFound)
	}
	db.FastForward(time.Hour)
	require.NoError(t, l.Finish(ctx, &Result{Text: "answer"}, nil))
	got, err := s.Get(ctx, owner, initial.ID)
	require.NoError(t, err)
	require.Equal(t, Completed, got.Status)
	require.Equal(t, "answer", got.Result.Text)
	require.Equal(t, Lifetime-time.Hour, db.TTL(l.key))
	db.FastForward(Lifetime)
	_, err = s.Get(ctx, owner, initial.ID)
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, l.Finish(ctx, nil, &Failure{"late", 500}), ErrConflict)
	require.Empty(t, db.Keys())
	next, _, err := s.Start(ctx, owner, "batch", nil)
	require.NoError(t, err)
	require.Equal(t, next.ID, initial.ID)
	require.ErrorIs(t, l.Finish(ctx, nil, &Failure{"late", 500}), ErrConflict)
}
func TestTaskInterruptedAndNoReplay(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	owner := Owner{1, 2, 3}
	initial, l, err := s.Start(ctx, owner, "key", nil)
	require.NoError(t, err)
	r := l.record
	r.CreatedAt = time.Now().Add(-Timeout - 2*time.Minute).Unix()
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	require.NoError(t, db.Set(l.key, string(raw)))
	got, err := s.Get(ctx, owner, initial.ID)
	require.NoError(t, err)
	require.Equal(t, Failed, got.Status)
	require.Equal(t, "execution_interrupted", got.Error.Code)
	_, retry, err := s.Start(ctx, owner, "key", nil)
	require.NoError(t, err)
	require.Nil(t, retry)
}

func TestTaskResultValidation(t *testing.T) {
	for status, code := range map[int]string{413: "file_too_large", 507: "video_relay_storage"} {
		_, failure := Extract(status, nil)
		require.Equal(t, &Failure{code, status}, failure)
	}
	for _, bad := range []string{"", `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"no video"}]}]}`, `{"status":"incomplete"}`, `{"status":"completed","output":[{"type":"video_read_call","status":"completed"}]}`} {
		result, failure := Extract(200, []byte(bad))
		require.Nil(t, result)
		require.NotNil(t, failure)
	}
	result, failure := Extract(400, []byte("sensitive error"))
	require.Nil(t, result)
	require.Equal(t, &Failure{"invalid_video_or_request", 400}, failure)
}
