package openaivideo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
)

const (
	// One tool call can span several serial video_view calls. Keep the
	// upstream 12-frame limit, inference turn count and byte budget intact.
	autoBatches  = 5
	maxBatches   = 15
	maxFPS       = 60
	frameEpsilon = 1e-9
)

type sampler struct {
	target                float64 // optional client target; otherwise use the model's fps
	batches, count, bytes int
}

func (s *sampler) exhausted() bool {
	return s.batches >= maxBatches || s.bytes >= DefaultMaxTurnFrameBytes
}

// Avoid an extra frame for floating point noise at an exact window boundary.
func frameCount(duration, fps float64) int {
	return max(1, int(math.Ceil(duration*fps-frameEpsilon)))
}

func (s *sampler) sample(ctx context.Context, v Viewer, ref string, start, end, fps float64) ([]string, videotask.Frames, error) {
	limit := maxBatches
	if s.target > 0 {
		fps = s.target
	} else {
		limit = min(limit, s.batches+autoBatches)
	}
	frames := videotask.Frames{RequestedFPS: fps}
	var images []string
	rate := min(fps, float64(maxFPS))
	for pos := start; pos < end; {
		if err := ctx.Err(); err != nil {
			return nil, frames, err
		}
		remaining := DefaultMaxTurnFrameBytes - s.bytes
		if remaining <= 0 || s.batches >= limit {
			return nil, frames, NewFrameBudgetExceededError()
		}

		// Use real frame sizes to spread the remaining samples over the full
		// interval. Leave headroom for frames with more detail.
		capacity := (limit - s.batches) * maxFrames
		if s.count > 0 {
			average := max(1, (s.bytes+s.count-1)/s.count)
			capacity = min(capacity, max(1, remaining/(average+average/4)))
		}
		if frameCount(end-pos, rate) > capacity {
			rate = float64(capacity) / (end - pos)
		}
		next := end
		if n := frameCount(end-pos, rate); n > maxFrames {
			// Balance the last two windows too. For example, 2.6s at 4.62
			// fps would otherwise send a final ~2.6ms sliver to the decoder.
			windows := (n + maxFrames - 1) / maxFrames
			take := (n + windows - 1) / windows
			next = pos + float64(take)/rate
		}
		if next <= pos {
			return nil, frames, postUploadFailure("video_tool_arguments")
		}
		s.batches++
		batch := videotask.Sampling{
			Start: pos, End: next, RequestedFPS: fps, FPS: rate, Planned: frameCount(next-pos, rate),
			Batch: s.batches, Total: s.count,
		}
		imgs, err := v.View(WithFrameByteBudget(ctx, remaining), ref, pos, next, rate)
		// A later empty window is the end of the clip. Never infer from an
		// empty first read or discard an upstream error after partial success.
		if errors.Is(err, ErrNoVideoFrames) && s.count > 0 {
			imgs = nil
			err = nil
		}
		if err == nil && len(imgs) == 0 && s.count == 0 {
			err = ErrNoVideoFrames
		}
		if err == nil && len(imgs) > maxFrames {
			err = errors.New("unexpected frame count")
		}
		if err == nil {
			for _, img := range imgs {
				if len(img) > remaining {
					err = NewFrameBudgetExceededError()
					break
				}
				remaining -= len(img)
			}
		}
		batch.Count = len(imgs)
		if err == nil {
			s.count += len(imgs)
			s.bytes = DefaultMaxTurnFrameBytes - remaining
			batch.Total = s.count
		}
		videotask.RecordSampling(ctx, batch)
		attrs := []any{"task_id", videotask.TaskID(ctx), "batch", batch.Batch, "start_seconds", pos, "end_seconds", next,
			"requested_fps", fps, "fps", rate, "planned", batch.Planned, "returned", batch.Count, "total_frames", s.count}
		if err != nil {
			failure := samplingFailure(ctx, err)
			if status, ok := errors.AsType[UpstreamStatusError](failure); ok && status.diagnostic == "" {
				attrs = append(attrs, "upstream_status", status.StatusCode())
			}
			slog.WarnContext(ctx, "video frame sampling failed", append(attrs, "code", FailureCode(failure))...)
			return nil, frames, failure
		}
		slog.InfoContext(ctx, "video frame sampling completed", attrs...)
		frames.Batches = append(frames.Batches, batch)
		frames.FPS = rate
		if len(imgs) == 0 {
			break
		}
		images = append(images, imgs...)
		frames.Count += len(imgs)
		pos = next
	}
	return images, frames, nil
}

func samplingFailure(ctx context.Context, err error) error {
	if errors.Is(err, ErrNoVideoFrames) {
		videotask.ToolFailure(ctx, err.Error())
		return postUploadFailure("video_no_frames")
	}
	// The raw MCP HTTP error can contain the provider's response body.
	// Preserve its status and discard the body before logging or publishing.
	if httpErr, ok := errors.AsType[mcpHTTPStatusError](err); ok {
		videotask.UpstreamFailure(ctx, httpErr.code, []byte(httpErr.body))
		return NewPostUploadStatusError(httpErr.code)
	}
	if status, ok := errors.AsType[UpstreamStatusError](err); ok && status.diagnostic == "" {
		videotask.UpstreamFailure(ctx, status.StatusCode(), status.ResponseBody())
	} else {
		videotask.ToolFailure(ctx, err.Error())
	}
	return videoFailure(ctx, err, "video_frame_read_failed")
}

// Preserve the actual sampling schedule for the model, including any rate
// change from the byte budget. The tool's original arguments are replayed intact.
func frameMessage(f videotask.Frames, start, end float64, left int) string {
	if f.Count == 0 {
		return fmt.Sprintf("0 frames returned for [%g, %g) seconds at %g fps (end of video reached). %d further reads available.", start, end, f.FPS, left)
	}
	if len(f.Batches) == 1 {
		return fmt.Sprintf("%d frames follow in order for [%g, %g) seconds at %g fps. %d further reads available.", f.Count, start, end, f.FPS, left)
	}
	var msg strings.Builder
	fmt.Fprintf(&msg, "%d frames follow in chronological order.", f.Count)
	for _, b := range f.Batches {
		if b.Count == 0 {
			_, _ = msg.WriteString(" End of video reached.")
			break
		}
		fmt.Fprintf(&msg, " [%g, %g) seconds at %g fps: %d frames.", b.Start, b.End, b.FPS, b.Count)
	}
	fmt.Fprintf(&msg, " %d further reads available.", left)
	return msg.String()
}
