package probe

import (
	"context"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestSSE(t *testing.T) {
	const done = `data: {"type":"response.completed","response":{"model":"gpt-6.3-astra","reasoning":{"effort":"high"},"output":[{"type":"reasoning","summary":["private"]},{"type":"message","content":[{"type":"output_text","text":"[7]"}]}],"usage":{"input_tokens":700,"output_tokens":18,"output_tokens_details":{"reasoning_tokens":13}}}}`
	for _, c := range []struct {
		line, status string
		code         int
	}{
		{done, "completed", 200}, {strings.Replace(done, Model, "mismatch", 1), "config_mismatch", 200},
		{strings.Replace(done, "high", "", 1), "config_unknown", 200},
		{strings.Replace(done, "high", "low", 1), "config_mismatch", 200}, {"data: [DONE]", "incomplete", 200},
		{`data: {"type":"response.incomplete"}`, "incomplete", 200},
		{"private", "http_429", 429}, {"data: invalid", "stream_error", 200},
	} {
		got := Execute(context.Background(), 35, 5, "only prompt", func(_ context.Context, body []byte) (*http.Response, error) {
			require.Contains(t, string(body), "only prompt")
			require.NotContains(t, string(body), "reference")
			return &http.Response{StatusCode: c.code, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"stale\"}\n" + c.line + "\n"))}, nil
		})
		require.Equal(t, c.status, got.Status)
		if got.Status == "completed" {
			require.Equal(t, "[7]", got.Answer)
			require.Equal(t, 13, got.Reasoning)
			require.Equal(t, 700, got.Input)
		} else {
			require.Empty(t, got.Answer)
		}
	}
}
