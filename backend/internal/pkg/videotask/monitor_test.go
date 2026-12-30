package videotask

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestVideoConcurrencyIsolation(t *testing.T) {
	s, _ := testStore(t)
	ctx := t.Context()
	owner := Owner{1, 23, 2}
	opts := Info{Source: "public", Model: "gpt-test"}
	body := []byte("private_url_never_reported")
	for _, rule := range []struct {
		scope string
		id    int64
		n     int
	}{
		{"global", 0, 2}, {"group", 0, 1}, {"groups", 2, 2}, {"keys", 23, 1},
	} {
		require.NoError(t, s.SetLimit(ctx, rule.scope, rule.id, rule.n))
	}
	original, first, err := s.StartVideo(ctx, owner, "same", body, opts)
	require.NoError(t, err)
	_, _, err = s.StartVideo(ctx, owner, "", nil, Info{Sync: true})
	require.ErrorIs(t, err, ErrKeyCapacity)
	_, second, err := s.StartVideo(ctx, Owner{1, 24, 2}, "", nil, Info{Sync: true})
	require.NoError(t, err)
	_, _, err = s.Start(ctx, Owner{1, 25, 14}, "", nil)
	require.ErrorIs(t, err, ErrCapacity)
	// Retrying a committed submission always returns the same task, even when full.
	again, duplicate, err := s.StartVideo(ctx, owner, "same", body, opts)
	require.NoError(t, err)
	require.Nil(t, duplicate)
	require.Equal(t, original.ID, again.ID)
	_, _, err = s.Start(ctx, owner, "same", []byte("different"))
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, s.SetLimit(ctx, "global", 0, 8))
	_, _, err = s.Start(ctx, Owner{1, 25, 2}, "", nil)
	require.ErrorIs(t, err, ErrGroupCapacity)
	_, third, err := s.Start(ctx, Owner{1, 25, 14}, "", nil)
	require.NoError(t, err)
	require.NoError(t, third.Finish(ctx, nil, &Failure{"invalid_video_or_request", 400}))
	Stage(first.Context(ctx), "uploading", 7123456)
	report, err := s.Report(ctx)
	require.NoError(t, err)
	require.Len(t, report.Tasks, 3)
	require.Equal(t, 1, report.Limits.Keys[23])
	require.Equal(t, 2, report.Limits.Groups[2])
	require.NoError(t, first.Finish(ctx, &Result{Text: "private_answer_never_reported"}, nil))
	Tracking(first.Context(ctx)).Billed(314, 0.012)
	Stage(first.Context(ctx), "reading", 7)
	require.NoError(t, second.Finish(ctx, nil, nil))
	report, err = s.Report(ctx)
	require.NoError(t, err)
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "never_reported")
	require.Contains(t, string(raw), "invalid_video_or_request")
	var found bool
	for _, row := range report.Tasks {
		if row.ID == original.ID {
			found = true
			require.Equal(t, "uploading", row.Stage)
			require.Equal(t, int64(7123456), row.Bytes)
			require.Equal(t, int64(314), row.Tokens)
			require.NotNil(t, row.Cost)
			require.Equal(t, 0.012, *row.Cost)
		}
	}
	require.True(t, found)
	require.NoError(t, s.SetLimit(ctx, "keys", 23, 0))
	_, _, err = s.Start(ctx, owner, "", nil)
	require.NoError(t, err)
	require.ErrorIs(t, s.SetLimit(ctx, "global", 0, 0), ErrInvalidLimit)
	require.ErrorIs(t, s.SetLimit(ctx, "group", 0, MaxConcurrent+1), ErrInvalidLimit)
	require.ErrorIs(t, s.SetLimit(ctx, "keys", -1, 1), ErrInvalidLimit)
}

func TestVideoConcurrencyAtomicAndCrashRecovery(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			_, _, err := s.Start(ctx, Owner{1, int64(i + 1), 2}, "", nil)
			if err == nil {
				admitted.Add(1)
			} else if !IsCapacity(err) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	require.Equal(t, int32(DefaultGroup), admitted.Load())
	db.FastForward(Timeout + 2*time.Minute)
	_, _, err := s.Start(ctx, Owner{1, 1, 2}, "", nil)
	require.NoError(t, err)
	db.FastForward(Lifetime)
	r, err := s.Report(ctx)
	require.NoError(t, err)
	require.Empty(t, r.Tasks)
}

func TestVideoTaskDetailedFailure(t *testing.T) {
	for _, syncMode := range []bool{false, true} {
		s, _ := testStore(t)
		owner := Owner{1, 31, 14}
		task, l, err := s.StartVideo(t.Context(), owner, "", nil, Info{Sync: syncMode})
		require.NoError(t, err)
		ctx := l.Context(t.Context())
		sample := Sampling{Start: 0.2, End: 0.4, RequestedFPS: 60, FPS: 60, Planned: 12, Count: 0, Total: 12, Batch: 2}
		RecordSampling(ctx, sample)
		Diagnose(ctx, 502, "video_frame_read_failed")
		_, generic := Extract(502, []byte("do not publish upstream response"))
		require.NoError(t, l.Finish(t.Context(), nil, generic))
		RecordSampling(ctx, Sampling{Total: 999})
		report, err := s.Report(t.Context())
		require.NoError(t, err)
		require.Len(t, report.Tasks, 1)
		require.Equal(t, "video_frame_read_failed", report.Tasks[0].Error)
		require.Equal(t, "sampling", report.Tasks[0].Stage)
		require.Equal(t, &sample, report.Tasks[0].Sampling)
		if !syncMode {
			got, err := s.Get(t.Context(), owner, task.ID)
			require.NoError(t, err)
			require.Equal(t, &Failure{"video_frame_read_failed", 502}, got.Error)
		}
	}
}
