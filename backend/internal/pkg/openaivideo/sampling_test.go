package openaivideo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/stretchr/testify/require"
)

type batchViewer struct {
	flexibleViewer
	view func(context.Context, float64, float64, float64) ([]string, error)
}

func (v *batchViewer) View(ctx context.Context, _ string, start, end, fps float64) ([]string, error) {
	v.views++
	return v.view(ctx, start, end, fps)
}

func samplingRequest(target float64) []byte {
	if target == 0 {
		return []byte(requestBody)
	}
	return []byte(strings.Replace(requestBody, `"type":"video_read"`, fmt.Sprintf(`"type":"video_read","sampling_fps":%g`, target), 1))
}

func TestVideoSampleReplay(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		end, fps, target, wantFPS float64
		n, batches                int
	}{
		{"old boundary", 2.6, 4.62, 0, 4.62, 13, 2},
		{"old excess", 2.6, 5, 0, 5, 13, 2},
		{"auto 30", 1, 30, 0, 30, 30, 3},
		{"auto 60", 1, 60, 0, 60, 60, 5},
		{"auto adjust", 10, 30, 0, 6, 60, 5},
		{"override 30", 2.6, 4, 30, 30, 78, 7},
		{"override 60", 2.6, 4, 60, 60, 156, 13},
		{"model excessive fps", 0.5, 120, 0, 60, 30, 3},
		{"long explicit", 60, 4, 60, 3, 180, 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var last float64
			var seen, moderated, turns int
			v := &batchViewer{view: func(_ context.Context, start, end, fps float64) ([]string, error) {
				require.Equal(t, last, start)
				require.Greater(t, end, start)
				if tc.end == 2.6 && tc.fps == 4.62 {
					require.Greater(t, end-start, 1.0)
				}
				require.InDelta(t, tc.wantFPS, fps, 1e-9)
				last = end
				n := int(math.Ceil((end-start)*fps - 1e-9))
				require.Positive(t, n)
				require.LessOrEqual(t, n, 12)
				imgs := make([]string, n)
				for i := range imgs {
					seen++
					imgs[i] = fmt.Sprintf("test_frame_%03d", seen)
				}
				return imgs, nil
			}}
			ctx := WithFrameModerator(WithFile(t.Context(), "file-control", []byte("control")), func(_ context.Context, imgs []string) error {
				for _, img := range imgs {
					moderated++
					require.Equal(t, fmt.Sprintf("test_frame_%03d", moderated), img)
				}
				return nil
			})
			out, err := runVideoFixture(ctx, samplingRequest(tc.target), v, func(b []byte) ([]byte, error) {
				turns++
				require.NotContains(t, string(b), "sampling_fps")
				if turns == 1 {
					args, _ := json.Marshal(map[string]float64{"start": 0, "end": tc.end, "fps": tc.fps})
					return []byte(fmt.Sprintf(`{"output":[{"type":"function_call","name":"video_read","call_id":"call_1","arguments":%q}]}`, args)), nil
				}
				require.Equal(t, int64(tc.n), ojson.GetBytesNoCopy(b, "input.3.content.#").Int())
				require.Equal(t, tc.n, moderated)
				if tc.batches == maxBatches {
					require.Equal(t, "none", ojson.GetBytesNoCopy(b, "tool_choice").String())
				}
				return []byte(strings.Replace(answerBody, `{"output"`, `{"status":"completed","output"`, 1)), nil
			})
			require.NoError(t, err)
			require.Equal(t, 2, turns)
			require.Equal(t, tc.end, last)
			require.Equal(t, tc.n, seen)
			require.Equal(t, tc.batches, v.views)
			require.NotContains(t, string(out), "test_frame_")
			result, failure := videotask.Extract(200, out)
			require.Nil(t, failure)
			require.Len(t, result.Reads, 1)
			frames := result.Reads[0].Frames
			require.NotNil(t, frames)
			require.Equal(t, tc.n, frames.Count)
			require.Len(t, frames.Batches, tc.batches)
			require.InDelta(t, tc.wantFPS, frames.FPS, 1e-9)
		})
	}
}

func TestVideoSampleFailureSafety(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		failAt     int
		failure    error
	}{
		{"empty first", "video_no_frames", 1, ErrNoVideoFrames},
		{"bad tool response", "video_frame_read_failed", 2, errors.New("secret URL")},
		{"upstream", "video_upstream_error", 2, NewPostUploadStatusError(502)},
		{"frame budget", "video_frame_budget", 1, NewFrameBudgetExceededError()},
		{"empty later", "", 2, ErrNoVideoFrames},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sampler{}
			v := &scriptedTurnViewer{fn: func(i int) ([]string, error) {
				if i == tc.failAt {
					return nil, tc.failure
				}
				return []string{"first"}, nil
			}}
			images, _, err := s.sample(t.Context(), v, "", 0, 1, 60)
			require.Equal(t, tc.failAt, v.calls)
			if tc.code == "" {
				require.NoError(t, err)
				require.Equal(t, []string{"first"}, images)
				return
			}
			require.Error(t, err)
			require.Equal(t, tc.code, FailureCode(err))
			require.NotContains(t, err.Error(), "secret")
			require.Empty(t, images)
		})
	}
	for _, bad := range []string{`"30"`, "0", "-1", "61", "null", "1e999"} {
		body := strings.Replace(string(samplingRequest(30)), `"sampling_fps":30`, `"sampling_fps":`+bad, 1)
		_, _, err := Reference([]byte(body))
		require.Error(t, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	v := &scriptedTurnViewer{fn: func(_ int) ([]string, error) { cancel(); return []string{"first"}, nil }}
	_, _, err := new(sampler).sample(ctx, v, "", 0, 1, 60)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, v.calls)
}

func TestVideoSampleByteBudget(t *testing.T) {
	s := sampler{target: 60}
	img := strings.Repeat("x", 240<<10)
	last := 0.0
	v := &batchViewer{view: func(ctx context.Context, start, end, fps float64) ([]string, error) {
		require.Equal(t, last, start)
		last = end
		require.Equal(t, DefaultMaxTurnFrameBytes-s.bytes, frameByteBudgetFromContext(ctx))
		imgs := make([]string, frameCount(end-start, fps))
		for i := range imgs {
			imgs[i] = img
		}
		return imgs, nil
	}}
	_, meta, err := s.sample(t.Context(), v, "", 0, 2.6, 60)
	require.NoError(t, err)
	require.Equal(t, 2.6, last)
	require.Less(t, meta.FPS, 60.0)
	require.LessOrEqual(t, s.bytes, DefaultMaxTurnFrameBytes)
	require.Greater(t, s.count, 12)
}
