// Package videorelay sends authenticated control messages, never video bytes.
package videorelay

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	MaxBytes = 256 << 20
	protocol = "sub2-video-v1"
)

var (
	ErrConfig   = errors.New("invalid video relay configuration (check private file, HTTPS endpoint, key and TOS hosts)")
	ErrWorker   = errors.New("video relay unavailable")
	ErrSource   = errors.New("video source rejected")
	ErrLarge    = errors.New("video exceeds relay size limit")
	hostPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]\.tos-[a-z0-9-]+\.(?:i?volces)\.com$`)
)

type Client struct {
	endpoint string
	hosts    map[string]bool
	cipher   cipher.AEAD
	http     *http.Client
}

func Load(path string) (*Client, error) {
	var cfg struct {
		Endpoint string
		Key      string
		Hosts    []string
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrConfig
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 32768 || st.Mode().Perm()&0007 != 0 {
		return nil, ErrConfig
	}
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if d.Decode(&cfg) != nil || d.Decode(new(any)) != io.EOF || len(cfg.Hosts) == 0 {
		return nil, ErrConfig
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Path == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, ErrConfig
	}
	key, err := base64.StdEncoding.DecodeString(cfg.Key)
	if err != nil || len(key) != 32 {
		return nil, ErrConfig
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrConfig
	}
	aead, err := cipher.NewGCM(b)
	if err != nil {
		return nil, ErrConfig
	}
	hosts := make(map[string]bool)
	for _, h := range cfg.Hosts {
		if !hostPattern.MatchString(h) {
			return nil, ErrConfig
		}
		hosts[h] = true
	}
	return &Client{
		endpoint: cfg.Endpoint, hosts: hosts, cipher: aead,
		http: &http.Client{
			Timeout:       220 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (c *Client) Allows(u *url.URL) bool {
	if c == nil || u == nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || !c.hosts[u.Host] || len(u.Path) < 2 || len(u.String()) > 8192 {
		return false
	}
	for name, values := range u.Query() {
		if strings.EqualFold(name, "X-Tos-Signature") && len(values) == 1 && values[0] != "" {
			return true
		}
	}
	return false
}

// A reference stays in memory only and is never serialized into the model request.
type Object struct {
	client *Client
	source string
	etag   string
	size   int64
}

func (o *Object) Size() int64 { return o.size }

type job struct {
	Op          string            `json:"op"`
	Expires     int64             `json:"expires"`
	Source      string            `json:"source,omitempty"`
	ETag        string            `json:"etag,omitempty"`
	Size        int64             `json:"size,omitempty"`
	Destination string            `json:"destination,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
}

type result struct {
	HTTPStatus int    `json:"http_status"`
	Status     string `json:"status"`
	Size       int64  `json:"size"`
	ETag       string `json:"etag"`
	Digest     string `json:"sha256"`
	Attempts   int    `json:"attempts"`
}

type wire struct {
	Box []byte `json:"box"`
}

// Every reply is independently encrypted, with the originating request nonce as AAD.
// An HTTP success without a valid receipt can never authorize /uploaded.
func (c *Client) call(ctx context.Context, j job) (result, error) {
	var out result
	j.Expires = time.Now().Add(60 * time.Second).Unix()
	plain, err := json.Marshal(j)
	if err != nil {
		return out, ErrWorker
	}
	n := make([]byte, c.cipher.NonceSize())
	_, _ = rand.Read(n)
	body, err := json.Marshal(wire{c.cipher.Seal(n, n, plain, []byte(protocol))})
	if err != nil {
		return out, ErrWorker
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return out, ErrWorker
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	start := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		return out, ErrWorker
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		slog.Warn("video relay gateway error", "operation", j.Op, "http_status", resp.StatusCode)
		return out, ErrWorker
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
	var w wire
	if err != nil || len(data) > 8192 || json.Unmarshal(data, &w) != nil || len(w.Box) < len(n)+c.cipher.Overhead() {
		return out, ErrWorker
	}
	payload, err := c.cipher.Open(nil, w.Box[:len(n)], w.Box[len(n):], append([]byte(protocol+"/reply/"), n...))
	if err != nil || json.Unmarshal(payload, &out) != nil {
		return result{}, ErrWorker
	}
	if out.Status != "ok" {
		switch out.Status {
		case "invalid_source":
			return result{}, ErrSource
		case "too_large":
			return result{}, ErrLarge
		case "source_unavailable", "upload_failed", "network_error", "busy", "deadline":
			slog.Warn("video relay operation failed", "operation", j.Op, "reason", out.Status, "attempts", out.Attempts)
		}
		return result{}, ErrWorker
	}
	slog.Info("video relay completed", "operation", j.Op, "bytes", out.Size, "attempts", out.Attempts, "elapsed_ms", time.Since(start).Milliseconds())
	return out, nil
}

func (c *Client) Health(ctx context.Context) error {
	out, err := c.call(ctx, job{Op: "health"})
	if err != nil {
		return err
	}
	if out.HTTPStatus < 200 || out.HTTPStatus >= 500 || out.HTTPStatus == 429 || out.HTTPStatus == 408 {
		return ErrWorker
	}
	slog.Info("video storage HTTPS reachable", "root_http_status", out.HTTPStatus)
	return nil
}

func (c *Client) Inspect(ctx context.Context, u *url.URL) (*Object, error) {
	if !c.Allows(u) {
		return nil, ErrSource
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	out, err := c.call(ctx, job{Op: "inspect", Source: u.String()})
	if err != nil {
		return nil, err
	}
	if out.Size > MaxBytes {
		return nil, ErrLarge
	}
	if out.Size < 24 || out.ETag == "" || len(out.ETag) > 192 {
		return nil, ErrSource
	}
	return &Object{client: c, source: u.String(), etag: out.ETag, size: out.Size}, nil
}

func (o *Object) Upload(ctx context.Context, u *url.URL, headers map[string]string) error {
	if o == nil || u == nil || u.Scheme != "https" || u.RawQuery == "" || u.User != nil || u.Fragment != "" ||
		(!strings.HasSuffix(u.Host, ".oaiusercontent.com") && !strings.HasSuffix(u.Host, ".blob.core.windows.net")) {
		return ErrWorker
	}
	safe := map[string]string{}
	for k, v := range headers {
		h := strings.ToLower(k)
		if h == "content-type" || h == "x-ms-version" || h == "x-ms-blob-content-type" || h == "x-ms-encryption-scope" || strings.HasPrefix(h, "x-ms-meta-") {
			safe[h] = v
		}
	}
	out, err := o.client.call(ctx, job{Op: "upload", Source: o.source, Size: o.size, ETag: o.etag, Destination: u.String(), Headers: safe})
	if err != nil {
		return err
	}
	digest, err := hex.DecodeString(out.Digest)
	if err != nil || len(digest) != 32 || out.Size != o.size || out.ETag != o.etag || out.Attempts < 1 || out.Attempts > 3 {
		return ErrWorker
	}
	return nil
}
