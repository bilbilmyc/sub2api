// Package probe defines the fixed, tool-free request and reads only public answer
// text and accounting data. It never retains stream events, headers or reasoning.
package probe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	Model   = "gpt-6.3-astra"
	Effort  = "high"
	Timeout = 120 * time.Second
)

type Result struct {
	Account   int64  `json:"account"`
	Proxy     int64  `json:"proxy"`
	Started   int64  `json:"started"`
	Status    string `json:"status"`
	Code      int    `json:"http"`
	Model     string `json:"model"`
	Effort    string `json:"effort"`
	Answer    string `json:"answer,omitempty"`
	FirstMS   int64  `json:"first_ms"`
	ElapsedMS int64  `json:"elapsed_ms"`
	Input     int    `json:"input"`
	Output    int    `json:"output"`
	Reasoning int    `json:"reasoning"`
	Cached    int    `json:"cached"`
}

type Send func(ctx context.Context, body []byte) (*http.Response, error)

func Execute(parent context.Context, id, proxy int64, prompt string, send Send) (out Result) {
	body, _ := json.Marshal(map[string]any{
		"model": Model, "reasoning": map[string]string{"effort": Effort}, "store": false, "stream": true,
		"instructions": "独立完成用户给出的任务。只返回题目要求的最终 JSON，不使用工具。",
		"input":        []any{map[string]any{"role": "user", "content": []any{map[string]string{"type": "input_text", "text": prompt}}}},
	})
	start := time.Now()
	ctx, cancel := context.WithTimeout(parent, Timeout)
	defer cancel()
	out = Result{Account: id, Proxy: proxy, Started: start.UnixMilli(), Status: "transport", Reasoning: -1, Cached: -1}
	defer func() {
		out.ElapsedMS = time.Since(start).Milliseconds()
		if ctx.Err() != nil && out.Status != "completed" {
			out.Status = "timeout"
			if ctx.Err() == context.Canceled {
				out.Status = "cancelled"
			}
		}
	}()
	resp, err := send(ctx, body)
	if err != nil || resp == nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()
	out.Code = resp.StatusCode
	if out.Code != http.StatusOK {
		out.Status = "http_" + strconv.Itoa(out.Code)
		return
	}
	out.Status = "incomplete"
	scan := bufio.NewScanner(io.LimitReader(resp.Body, 8<<20))
	scan.Buffer(make([]byte, 16384), 2<<20)
	var answer strings.Builder
	for scan.Scan() {
		line, ok := bytes.CutPrefix(scan.Bytes(), []byte("data:"))
		if !ok {
			continue
		}
		line = bytes.TrimSpace(line)
		if bytes.Equal(line, []byte("[DONE]")) {
			return
		}
		var ev struct {
			Type     string          `json:"type"`
			Delta    json.RawMessage `json:"delta"`
			Response struct {
				Model     string `json:"model"`
				Status    string `json:"status"`
				Reasoning struct {
					Effort string `json:"effort"`
				} `json:"reasoning"`
				Usage struct {
					In       int `json:"input_tokens"`
					Out      int `json:"output_tokens"`
					InDetail struct {
						Cached *int `json:"cached_tokens"`
					} `json:"input_tokens_details"`
					OutDetail struct {
						Reasoning *int `json:"reasoning_tokens"`
					} `json:"output_tokens_details"`
				} `json:"usage"`
				Output []struct {
					Type    string `json:"type"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"output"`
			} `json:"response"`
		}
		if json.Unmarshal(line, &ev) != nil {
			out.Status = "stream_error"
			return
		}
		r := &ev.Response
		if r.Model != "" {
			out.Model = r.Model
		}
		if r.Reasoning.Effort != "" {
			out.Effort = r.Reasoning.Effort
		}
		if r.Usage.InDetail.Cached != nil {
			out.Cached = *r.Usage.InDetail.Cached
		}
		if r.Usage.OutDetail.Reasoning != nil {
			out.Reasoning = *r.Usage.OutDetail.Reasoning
		}
		if r.Usage.In > 0 || r.Usage.Out > 0 {
			out.Input = r.Usage.In
			out.Output = r.Usage.Out
		}
		switch ev.Type {
		case "response.output_text.delta":
			var delta string
			if json.Unmarshal(ev.Delta, &delta) != nil {
				out.Status = "stream_error"
				return
			}
			if answer.Len() == 0 && delta != "" {
				out.FirstMS = time.Since(start).Milliseconds()
			}
			_, _ = answer.WriteString(delta)
			if answer.Len() > 8192 {
				out.Status = "too_long"
				return
			}
		case "response.refusal.delta":
			out.Status = "refusal"
			return
		case "response.failed", "error":
			out.Status = "upstream_error"
			return
		case "response.incomplete":
			return
		case "response.completed":
			if r.Status != "" && r.Status != "completed" {
				return
			}
			if out.Model == "" || out.Effort == "" {
				out.Status = "config_unknown"
				return
			}
			if out.Model != Model || out.Effort != Effort {
				out.Status = "config_mismatch"
				return
			}
			var final strings.Builder
			hasFinal := false
			for _, item := range r.Output {
				if item.Type == "reasoning" {
					continue
				}
				if item.Type != "message" {
					out.Status = "unexpected_output"
					return
				}
				for _, part := range item.Content {
					if part.Type == "refusal" {
						out.Status = "refusal"
						return
					}
					if part.Type == "output_text" {
						hasFinal = true
						_, _ = final.WriteString(part.Text)
					}
				}
			}
			out.Answer = answer.String()
			if hasFinal {
				out.Answer = final.String()
			}
			if len(out.Answer) > 8192 {
				out.Answer = ""
				out.Status = "too_long"
				return
			}
			out.Status = "completed"
			return
		}
	}
	return
}
