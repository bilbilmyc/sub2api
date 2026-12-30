package routes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/Wei-Shaw/sub2api/internal/server/drain"
)

// Do not persist client credentials or cookies. Rebuild auth from a fresh
// database lookup and run the normal IP, account, group and billing checks.
type queuedVideoRequest struct {
	Body       []byte
	Header     http.Header
	RemoteAddr string
	Host       string
	Credential [32]byte
}

func packVideoRequest(req *http.Request, key string, body []byte) ([]byte, error) {
	headers := make(http.Header)
	for _, name := range []string{"User-Agent", "X-Real-IP", "X-Forwarded-For", "CF-Connecting-IP", "True-Client-IP", "X-Forwarded-Proto", "Originator", "OpenAI-Beta", "Session-Id", "Conversation-Id", "X-Codex-Beta-Features", "X-Codex-Turn-Metadata"} {
		for _, value := range req.Header.Values(name) {
			headers.Add(name, value)
		}
	}
	return json.Marshal(queuedVideoRequest{Body: body, Header: headers, RemoteAddr: req.RemoteAddr, Host: req.Host, Credential: sha256.Sum256([]byte(key))})
}

// One poller per instance. A Redis claim, not a process-local worker count,
// guards the shared quota. No goroutines or HTTP connections wait per job.
func (h *videoTasks) dispatch(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		for range videotask.MaxConcurrent {
			if ctx.Err() != nil || h.draining() {
				return
			}
			done := drain.TrackVideoTask()
			if h.draining() {
				done()
				return
			}
			claimCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			job, err := h.queue.Claim(claimCtx)
			cancel()
			if err != nil || job == nil {
				done()
				if err != nil && ctx.Err() == nil {
					slog.Warn("video queue claim failed")
				}
				break
			}
			go func() {
				defer done()
				h.runQueued(job)
			}()
		}
	}
}

func (h *videoTasks) runQueued(job *videotask.Job) {
	fail := func(code string, status int) {
		publishVideoResult(job.ID, job.Lease, nil, &videotask.Failure{Code: code, HTTPStatus: status})
	}
	var p queuedVideoRequest
	if json.Unmarshal(job.Payload, &p) != nil || p.Header == nil {
		fail("queue_unavailable", 503)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	k, err := h.lookup(ctx, job.Owner.KeyID)
	if err != nil || k == nil || !k.IsActive() || videoOwner(k) != job.Owner || k.Key == "" || sha256.Sum256([]byte(k.Key)) != p.Credential || !h.enabled(ctx, k) {
		fail("access_denied", 403)
		return
	}
	reqCtx := context.WithValue(context.Background(), taskOwnerKey{}, job.Owner)
	req, err := http.NewRequestWithContext(job.Lease.Context(reqCtx), http.MethodPost, "/v1/responses", bytes.NewReader(p.Body))
	if err != nil {
		fail("queue_unavailable", 503)
		return
	}
	req.Header = p.Header
	req.Header.Set("Authorization", "Bearer "+k.Key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.RequestURI = req.URL.Path
	req.RemoteAddr, req.Host = p.RemoteAddr, p.Host
	h.run(req, job.ID, job.Lease)
}
