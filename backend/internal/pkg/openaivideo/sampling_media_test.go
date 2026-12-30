//go:build video_ffmpeg

package openaivideo

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// This offline integration test uses FFmpeg in place of the hosted tool.
// Comparing every decoded JPEG with an unsplit decode catches frame shifts
// and duplicates at the joins, even when the total frame count looks right.
func TestVideoSamplingFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	require.NoError(t, err)
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), ffmpeg, append([]string{"-nostdin", "-v", "error"}, args...)...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		require.NoError(t, err, "%s", stderr.String())
		return out
	}
	for _, fps := range []int{30, 60} {
		t.Run(fmt.Sprintf("%dfps", fps), func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "clip.mp4")
			run("-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=320x180:rate=%d:duration=2.6", fps), "-c:v", "mpeg4", "-q:v", "3", file)
			decode := func(start, end float64) []string {
				data := run("-ss", fmt.Sprintf("%.9f", start), "-i", file, "-t", fmt.Sprintf("%.9f", end-start), "-an", "-threads", "1", "-c:v", "mjpeg", "-q:v", "4", "-f", "image2pipe", "pipe:1")
				var frames []string
				for len(data) > 0 {
					i := bytes.Index(data, []byte{0xff, 0xd9})
					require.NotEqual(t, -1, i)
					frames = append(frames, "data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString(data[:i+2]))
					data = data[i+2:]
				}
				return frames
			}
			whole := decode(0, 2.6)
			require.Len(t, whole, 26*fps/10)
			s := sampler{target: float64(fps)}
			v := &batchViewer{view: func(_ context.Context, start, end, rate float64) ([]string, error) {
				require.InDelta(t, float64(fps), rate, 1e-8)
				return decode(start, end), nil
			}}
			got, _, err := s.sample(t.Context(), v, "", 0, 2.6, 4)
			require.NoError(t, err)
			require.Len(t, got, len(whole))
			for i := range whole {
				require.True(t, got[i] == whole[i], "frame %d differs", i)
			}
			t.Logf("matched %d frames in %d batches, %d bytes", len(whole), s.batches, s.bytes)
		})
	}
}
