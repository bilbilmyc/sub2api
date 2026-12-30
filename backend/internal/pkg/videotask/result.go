package videotask

import (
	"encoding/json"
	"strings"
)

// Project only answer text, sampling metadata and numerical usage. Upstream response
// objects may also contain request metadata, media or encrypted reasoning.
type Result struct {
	Text  string `json:"output_text"`
	Reads []Read `json:"video_reads"`
	Usage Usage  `json:"usage"`
}

// Frames contains only numeric sampling metadata from a completed read.
type Frames struct {
	FPS          float64    `json:"fps"`
	RequestedFPS float64    `json:"requested_fps,omitempty"`
	Count        int        `json:"count"`
	Batches      []Sampling `json:"batches,omitempty"`
}

type Read struct {
	Frames *Frames `json:"frames,omitempty"`
	Start  float64 `json:"start_seconds"`
	End    float64 `json:"end_seconds"`
}

type Usage struct {
	Input  int64 `json:"input_tokens"`
	Output int64 `json:"output_tokens"`
	Total  int64 `json:"total_tokens"`
}

func Extract(status int, body []byte) (*Result, *Failure) {
	if status != 200 {
		code := "gateway_error"
		switch status {
		case 413:
			code = "file_too_large"
		case 507:
			code = "video_relay_storage"
		case 400, 422:
			code = "invalid_video_or_request"
		case 401, 403:
			code = "access_denied"
		case 402:
			code = "billing_error"
		case 429:
			code = "rate_limited"
		case 504:
			code = "upstream_timeout"
		}
		return nil, &Failure{code, status}
	}
	var envelope struct {
		Status string `json:"status"`
		Usage  Usage  `json:"usage"`
		Output []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Read
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if json.Unmarshal(body, &envelope) != nil || envelope.Status != "completed" {
		return nil, &Failure{"incomplete_response", 502}
	}
	result := &Result{Usage: envelope.Usage}
	var texts []string
	for _, item := range envelope.Output {
		switch item.Type {
		case "video_read_call":
			if item.Status == "completed" {
				result.Reads = append(result.Reads, item.Read)
			}
		case "message":
			for _, part := range item.Content {
				if part.Type == "output_text" {
					texts = append(texts, part.Text)
				}
			}
		}
	}
	result.Text = strings.TrimSpace(strings.Join(texts, "\n"))
	if len(result.Reads) == 0 || result.Text == "" {
		return nil, &Failure{"video_not_read", 502}
	}
	if len(result.Text) > 1<<20 || len(result.Reads) > 1024 {
		return nil, &Failure{"result_too_large", 502}
	}
	return result, nil
}
