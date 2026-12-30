package monitor

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type feishu struct {
	url, secret string
	client      *http.Client
}

var hookPattern = regexp.MustCompile(`^https://open\.feishu\.cn/open-apis/bot/v2/hook/[a-zA-Z0-9_-]{16,128}$`)

func newFeishu(url, secret string) *feishu {
	if !hookPattern.MatchString(url) {
		return nil
	}
	return &feishu{url, secret, &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

var descriptions = map[string]string{
	"success": "最终成功率", "switch": "换号请求占比", "limit": "上游 429 占比", "streak": "账号连续失败次数", "queue": "视频最长排队秒数", "offline": "分组可用账号数", "full": "视频排队被拒次数",
}

func formatEvents(items []event) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Sub2API 业务监控 · 近 5 分钟 · %d 项变更", len(items))
	for i, e := range items {
		if i == 15 {
			fmt.Fprint(&b, "\n其余变更请查看监控中心")
			break
		}
		state := "告警"
		if e.Recovered {
			state = "恢复"
		}
		scope := "全站"
		if e.Group > 0 {
			scope = fmt.Sprintf("分组 #%d", e.Group)
		}
		if e.Account > 0 {
			scope = fmt.Sprintf("账号 #%d", e.Account)
		}
		fmt.Fprintf(&b, "\n[%s] %s · %s ", state, scope, descriptions[e.Kind])
		if e.Total > 0 {
			fmt.Fprintf(&b, "%.1f%%（%d/%d）", 100*float64(e.Value)/float64(e.Total), e.Value, e.Total)
		} else {
			fmt.Fprint(&b, e.Value)
		}
	}
	return b.String()
}

// https://open.feishu.cn/document/client-docs/bot-v3/add-custom-bot
func (f *feishu) send(ctx context.Context, now time.Time, items []event) bool {
	return f.sendText(ctx, now, formatEvents(items))
}
func (f *feishu) sendText(ctx context.Context, now time.Time, text string) bool {
	payload := map[string]any{"msg_type": "text", "content": map[string]string{"text": text}}
	if f.secret != "" {
		ts := strconv.FormatInt(now.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(ts+"\n"+f.secret))
		payload["timestamp"] = ts
		payload["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.url, bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := f.client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	var reply struct {
		Code *int `json:"code"`
	}
	return res.StatusCode == 200 && json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&reply) == nil && reply.Code != nil && *reply.Code == 0
}
