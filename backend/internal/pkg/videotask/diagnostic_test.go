package videotask

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestVideoDiagnosticPrivate(t *testing.T) {
	for _, syncMode := range []bool{false, true} {
		s, _ := testStore(t)
		owner := Owner{1, 31, 14}
		task, lease, err := s.StartVideo(t.Context(), owner, "", nil, Info{Sync: syncMode})
		require.NoError(t, err)
		const requestID = "d12a33de-70d9-4f45-b131-a04e49f061ae"
		ctx := lease.Context(context.WithValue(t.Context(), ctxkey.RequestID, requestID))
		BeginAttempt(ctx, 1)
		UpstreamFailure(ctx, 401, []byte("Unauthorized"))
		BeginAttempt(ctx, 2)
		UpstreamFailure(ctx, 503, []byte(`{"error":{"message":"Video decoder failed for file-123 user@example.org https://example.org/?sig=private","arguments":"input video"},"input":"request","key":"sk-private"}`))
		GatewayFailure(ctx, "Video upstream request failed")
		require.NoError(t, lease.Finish(ctx, nil, &Failure{"gateway_error", 502}))
		report, err := s.Report(ctx)
		require.NoError(t, err)
		require.Len(t, report.Tasks, 1)
		require.Equal(t, int64(502), report.Tasks[0].HTTP)
		require.Equal(t, &ErrorDetail{RequestID: requestID, AccountID: 2, UpstreamHTTP: 503, Source: "upstream", Raw: "Video decoder failed for [redacted]"}, report.Tasks[0].ErrorDetail)
		if !syncMode {
			got, err := s.Get(ctx, owner, task.ID)
			require.NoError(t, err)
			b, err := json.Marshal(got)
			require.NoError(t, err)
			for _, word := range []string{"error_detail", "account_id", "decoder", requestID, "private"} {
				require.NotContains(t, string(b), word)
			}
		}
	}
}

func TestVideoDiagnosticFailClosed(t *testing.T) {
	s, _ := testStore(t)
	_, l, err := s.StartVideo(t.Context(), Owner{1, 31, 14}, "", nil, Info{})
	require.NoError(t, err)
	ctx := l.Context(context.WithValue(t.Context(), ctxkey.RequestID, "sk-unsafe"))
	BeginAttempt(ctx, 42)
	for _, body := range []string{`{"error":{"message":"bad gateway"`, `{"arguments":"bad gateway"}`, `<html> bad gateway </html>`, strings.Repeat("video ", 12000), "sk-private"} {
		UpstreamFailure(ctx, 502, []byte(body))
		require.JSONEq(t, `{"account_id":42,"upstream_http":502,"source":"upstream"}`, l.tracker.adminError())
	}
	for _, msg := range []string{"Authorization: Bearer video file", "prompt=hello video", "Cookie: file=abc error", "api-key: video", "data:image/png;base64,AAAA video", "token: file", "https://host/video?key=abc video", "{user input}"} {
		require.Equal(t, "Decoder failed [redacted]", redactMessage("Decoder failed "+msg))
	}
	require.Less(t, len(redactMessage(strings.Repeat("file ", 1000))), 512)
	GatewayFailure(ctx, "timeout")
	BeginAttempt(ctx, 0)
	GatewayFailure(ctx, "Video file not found")
	require.JSONEq(t, `{"source":"gateway","reason":"video_file_not_found","raw":"Video file not found"}`, l.tracker.adminError())
	require.NoError(t, l.Finish(ctx, &Result{}, nil))
	report, err := s.Report(ctx)
	require.NoError(t, err)
	require.Len(t, report.Tasks, 1)
	require.Nil(t, report.Tasks[0].ErrorDetail)
}
