package videotask

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/tidwall/gjson"
)

// ErrorDetail belongs only to the admin monitor. It is never embedded in
// Task, Failure, public error responses or queue envelopes.
type ErrorDetail struct {
	Reason       string `json:"reason,omitempty"`
	RequestID    string `json:"request_id,omitempty"`
	AccountID    int64  `json:"account_id,omitempty"`
	UpstreamHTTP int    `json:"upstream_http,omitempty"`
	Source       string `json:"source,omitempty"`
	Raw          string `json:"raw,omitempty"`
}

type errorTrace struct {
	mu     sync.Mutex
	detail ErrorDetail
}

// Correlation headers can be client supplied. Keep only gateway UUIDs.
var requestUUID = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

// BeginAttempt resets any earlier account's failure on scheduler failover.
func BeginAttempt(ctx context.Context, accountID int64) {
	t := Tracking(ctx)
	if t == nil {
		return
	}
	id, _ := ctx.Value(ctxkey.RequestID).(string)
	if !requestUUID.MatchString(id) {
		id = ""
	}
	t.trace.mu.Lock()
	t.trace.detail = ErrorDetail{RequestID: id, AccountID: accountID}
	t.trace.mu.Unlock()
}

func (t *Tracker) adminError() string {
	t.trace.mu.Lock()
	defer t.trace.mu.Unlock()
	if t.trace.detail == (ErrorDetail{}) {
		return ""
	}
	b, err := json.Marshal(t.trace.detail)
	if err != nil {
		return ""
	}
	return string(b)
}

// Treat upstream messages as untrusted. Never persist headers, whole
// envelopes, arguments, nested JSON, URLs, arbitrary identifiers or prose.
// Preserve diagnostic vocabulary and original casing, masking other runs.
var diagnosticWords = func() map[string]bool {
	words := make(map[string]bool)
	for _, word := range strings.Fields(`
 a an the is are was were has have had been cannot can could not and or to for in from of with on at as by this your it
 unavailable available reached exceeded exceed exceeds limit maximum minimum too large small insufficient full temporary temporarily
 file files size video mp4 media content type unsupported invalid empty missing found failed failure rejected malformed corrupt corrupted
 input output upload uploaded download transfer service storage memory budget request requests response message upstream downstream client server
 internal error errors bad gateway timeout out timed time deadline connection reset closed aborted refused peer idle read write stream
 ended unexpected eof context canceled cancelled incomplete network transport status http https json rpc mcp tool call arguments parameter
 invalid_request_error upstream_error rate_limit_exceeded server_error insufficient_quota context_length_exceeded
 openai openaivideo video_read video_view frame frames image images data returned no decode decoder decoding encoding format metadata
 authentication_error invalid_api_key timeout_error failed_required_action invalid_request file_not_found gateway_error processing_error video_error failed_to_decode_video rate_limit_error content_policy_violation duration start end seconds range fps sampling rate processing permission denied unauthorized forbidden access expired authentication
 overloaded busy please retry later try again quota many more than must be between valid does do support supported enabled disabled
 required model account group relay preflight accessible source temporary url allow allowed expected one first over capacity key
 视频 文件 请求失败 服务不可用 网关错误 请求超时 视频解码失败 抽帧失败 无法读取视频 未返回画面
 `) {
		words[word] = true
	}
	return words
}()

// Drop the rest of a message once it starts quoting input or secrets.
// Even an ordinary diagnostic word could be part of a credential.
var sensitiveSuffix = regexp.MustCompile(`(?i)\b(?:authorization|cookie|bearer|password|prompt|user_input|input_text|instructions|api[_-]?key|token|secret|signature|reasoning|data:image|https?://)\b|[\r\n{\[]`)

func redactMessage(message string) string {
	if len(message) > 2048 {
		message = message[:2048] + "…"
	}
	if loc := sensitiveSuffix.FindStringIndex(message); loc != nil {
		message = message[:loc[0]] + " [redacted]"
	}
	var b strings.Builder
	masked, visible := false, false
	for _, part := range strings.Fields(message) {
		if b.Len() >= 448 {
			_, _ = b.WriteString(" …")
			break
		}
		word := strings.Trim(part, ".,:;!?()，。；：")
		if len(part) > 48 || !diagnosticWords[strings.ToLower(word)] {
			if !masked {
				if b.Len() > 0 {
					_ = b.WriteByte(' ')
				}
				_, _ = b.WriteString("[redacted]")
			}
			masked = true
			continue
		}
		if b.Len() > 0 {
			_ = b.WriteByte(' ')
		}
		_, _ = b.WriteString(part)
		masked = false
		visible = true
	}
	if !visible {
		return ""
	}
	return b.String()
}

// Select error message fields only. A successful inference body may contain
// video frames, user input or reasoning and must never be passed here.
func UpstreamFailure(ctx context.Context, status int, body []byte) {
	t := Tracking(ctx)
	if t == nil {
		return
	}
	var msg string
	if len(body) <= 64<<10 {
		raw := strings.TrimSpace(string(body))
		if strings.HasPrefix(raw, "{") {
			if json.Valid(body) {
				for _, path := range []string{"error.message", "response.error.message", "detail", "message", "error"} {
					if value := gjson.Get(raw, path); value.Type == gjson.String && value.Str != "" {
						msg = value.Str
						break
					}
				}
			}
		} else if !strings.HasPrefix(raw, "[") && !strings.HasPrefix(raw, "<") {
			msg = raw
		}
	}
	if status < 400 || status > 599 {
		status = 0
	}
	t.capture("upstream", status, msg)
}

func ToolFailure(ctx context.Context, message string) {
	if t := Tracking(ctx); t != nil {
		t.capture("tool", 0, message)
	}
}

func GatewayFailure(ctx context.Context, message string) {
	if t := Tracking(ctx); t != nil {
		t.capture("gateway", 0, message)
	}
}

func (t *Tracker) capture(source string, status int, message string) {
	raw := redactMessage(message)
	t.trace.mu.Lock()
	defer t.trace.mu.Unlock()
	// Never overwrite the origin with a generic final gateway message.
	if t.trace.detail.Source != "" && source == "gateway" {
		return
	}
	// Only identify exact local errors. A provider cannot choose UI labels.
	t.trace.detail.Reason = ""
	if source == "gateway" {
		switch message {
		case "Video file not found":
			t.trace.detail.Reason = "video_file_not_found"
		case "Video relay preflight failed":
			t.trace.detail.Reason = "video_relay_unavailable"
		case "Video source is not an accessible MP4":
			t.trace.detail.Reason = "invalid_video_source"
		}
	}
	t.trace.detail.Source = source
	t.trace.detail.UpstreamHTTP = status
	t.trace.detail.Raw = raw
}
