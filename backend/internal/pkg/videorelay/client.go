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
	"unicode/utf8"
)

const protocol = "sub2-video-v1"

var (
	ErrConfig    = errors.New("invalid video relay configuration (check private file, HTTPS endpoint, key and TOS hosts)")
	ErrWorker    = errors.New("video relay unavailable")
	ErrSource    = errors.New("video source rejected")
	ErrLarge     = errors.New("video size rejected by transfer service")
	ErrStorage   = errors.New("insufficient video relay scratch space")
	hostPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]\.tos-[a-z0-9-]+\.(?:i?volces)\.com$`)
	ownerPattern = regexp.MustCompile(`^[0-9]{1,32}$`)
)

type Client struct {
	endpoint     string
	hosts        map[string]bool
	cipher       cipher.AEAD
	iamCipher    cipher.AEAD
	iamRules     []iamRule
	publicGroups []int64
	allOpenAI    bool
	http         *http.Client
}

// Only trusted local configuration grants a group access to an unsigned URL.
// A prefix must end on a directory boundary. Object names are decoded once.
type iamRule struct {
	VerifyOnly bool   `json:"verify_only,omitempty"`
	Until      int64  `json:"until,omitempty"`
	GroupID    int64  `json:"group_id"`
	Bucket     string `json:"bucket,omitempty"`
	OwnerID    string `json:"owner_id,omitempty"`
	Prefix     string `json:"prefix,omitempty"`
	Object     string `json:"object,omitempty"`
}

func validKey(key string) bool {
	if len(key) == 0 || len(key) > 1024 || !utf8.ValidString(key) || strings.ContainsAny(key, "\\%?#") {
		return false
	}
	for _, r := range key {
		if r < 32 || r == 127 {
			return false
		}
	}
	for _, part := range strings.Split(key, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func Load(path string) (*Client, error) {
	var cfg struct {
		Endpoint       string
		Key            string
		Hosts          []string
		IAMKey         string    `json:"iam_key"`
		IAMRules       []iamRule `json:"iam_rules"`
		PublicGroupIDs []int64   `json:"public_group_ids"`
		AllOpenAI      bool      `json:"public_all_openai_groups"`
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
	c := &Client{
		endpoint: cfg.Endpoint, hosts: hosts, cipher: aead,
		publicGroups: cfg.PublicGroupIDs, allOpenAI: cfg.AllOpenAI,
		http: &http.Client{
			Timeout:       220 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	for _, groupID := range cfg.PublicGroupIDs {
		if groupID <= 0 {
			return nil, ErrConfig
		}
	}
	if cfg.IAMKey != "" || len(cfg.IAMRules) != 0 {
		iamKey, err := base64.StdEncoding.DecodeString(cfg.IAMKey)
		if err != nil || len(iamKey) != 32 || bytes.Equal(key, iamKey) {
			return nil, ErrConfig
		}
		block, err := aes.NewCipher(iamKey)
		if err != nil {
			return nil, ErrConfig
		}
		c.iamCipher, err = cipher.NewGCM(block)
		if err != nil {
			return nil, ErrConfig
		}
		for _, rule := range cfg.IAMRules {
			known := rule.Bucket == "" && ownerPattern.MatchString(rule.OwnerID)
			if rule.OwnerID == "" {
				for host := range hosts {
					if bucket, _, _ := strings.Cut(host, "."); bucket == rule.Bucket {
						known = true
						break
					}
				}
			}
			if rule.GroupID <= 0 || rule.Until < 0 || !known || (rule.Prefix != "" && (!strings.HasSuffix(rule.Prefix, "/") || !validKey(strings.TrimSuffix(rule.Prefix, "/")))) ||
				(rule.Object != "" && (rule.Prefix != "" || !validKey(rule.Object))) {
				return nil, ErrConfig
			}
		}
		c.iamRules = cfg.IAMRules
	}
	return c, nil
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

// AllowsIAM deliberately excludes every query, including expired, empty or
// malformed signatures. Never escalate a failed signed request to the role.
func (c *Client) AllowsIAM(u *url.URL, groupID int64) bool {
	return c.iamAllowed(u, groupID, false)
}

// AllowsIAMUpload also rejects diagnostic permissions before account selection.
func (c *Client) AllowsIAMUpload(u *url.URL, groupID int64) bool {
	return c.iamAllowed(u, groupID, true)
}

func (c *Client) iamAllowed(u *url.URL, groupID int64, upload bool) bool {
	if c == nil || c.iamCipher == nil || groupID <= 0 || u == nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || len(u.String()) > 8192 || !hostPattern.MatchString(u.Host) || !strings.HasPrefix(u.Path, "/") || strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") {
		return false
	}
	key := strings.TrimPrefix(u.Path, "/")
	if !validKey(key) || (!strings.HasSuffix(key, ".mp4") && !strings.HasSuffix(key, ".MP4")) {
		return false
	}
	bucket, _, _ := strings.Cut(u.Host, ".")
	for _, rule := range c.iamRules {
		if (upload && rule.VerifyOnly) || (rule.Until != 0 && time.Now().Unix() >= rule.Until) {
			continue
		}
		// An owner rule only authorizes submission to the worker. It verifies
		// ownership and region before signing each read, including upload.
		scope := rule.OwnerID != "" || (c.hosts[u.Host] && rule.Bucket == bucket)
		if rule.GroupID == groupID && scope && strings.HasPrefix(key, rule.Prefix) && (rule.Object == "" || key == rule.Object) {
			return true
		}
	}
	return false
}

// A reference stays in memory only and is never serialized into the model request.
type Object struct {
	client        *Client
	source        string
	etag          string
	size          int64
	iamGroupID    int64
	publicGroupID int64
}

func (o *Object) Size() int64 { return o.size }

type job struct {
	PublicPlatform string            `json:"public_platform,omitempty"`
	PublicGroupID  int64             `json:"public_group_id,omitempty"`
	IAMGroupID     int64             `json:"iam_group_id,omitempty"`
	Op             string            `json:"op"`
	Expires        int64             `json:"expires"`
	Source         string            `json:"source,omitempty"`
	ETag           string            `json:"etag,omitempty"`
	Size           int64             `json:"size,omitempty"`
	Destination    string            `json:"destination,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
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
	IAM bool   `json:"iam,omitempty"`
}

// Every reply is independently encrypted, with the originating request nonce as AAD.
// An HTTP success without a valid receipt can never authorize /uploaded.
func (c *Client) call(ctx context.Context, j job) (result, error) {
	var out result
	// Only the authenticated public relay job carries this assertion. Signed
	// TOS and IAM use their existing paths and never inherit public access.
	if j.PublicGroupID > 0 && c.allOpenAI {
		j.PublicPlatform = "openai"
	}
	j.Expires = time.Now().Add(60 * time.Second).Unix()
	plain, err := json.Marshal(j)
	if err != nil {
		return out, ErrWorker
	}
	aead := c.cipher
	if j.IAMGroupID != 0 {
		if c.iamCipher == nil || j.IAMGroupID < 0 {
			return out, ErrSource
		}
		aead = c.iamCipher
	}
	n := make([]byte, aead.NonceSize())
	_, _ = rand.Read(n)
	body, err := json.Marshal(wire{Box: aead.Seal(n, n, plain, []byte(protocol)), IAM: j.IAMGroupID != 0})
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
	if err != nil || len(data) > 8192 || json.Unmarshal(data, &w) != nil || len(w.Box) < len(n)+aead.Overhead() {
		return out, ErrWorker
	}
	payload, err := aead.Open(nil, w.Box[:len(n)], w.Box[len(n):], append([]byte(protocol+"/reply/"), n...))
	if err != nil || json.Unmarshal(payload, &out) != nil {
		return result{}, ErrWorker
	}
	if out.Status != "ok" {
		switch out.Status {
		case "invalid_source":
			return result{}, ErrSource
		case "storage_exhausted":
			return result{}, ErrStorage
		case "too_large":
			return result{}, ErrLarge
		case "source_unavailable", "upload_failed", "network_error", "busy", "deadline", "role_unavailable":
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
	return c.InspectForGroup(ctx, u, 0)
}

func (c *Client) InspectForGroup(ctx context.Context, u *url.URL, groupID int64) (*Object, error) {
	var publicID int64
	timeout := 35 * time.Second
	if c.Allows(u) {
		groupID = 0
	} else if c.AllowsPublic(u, groupID) {
		publicID, groupID = groupID, 0
		timeout = 200 * time.Second // A NAS may require a complete GET during inspection.
	} else if !c.AllowsIAM(u, groupID) {
		return nil, ErrSource
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := c.call(ctx, job{Op: "inspect", Source: u.String(), IAMGroupID: groupID, PublicGroupID: publicID})
	if err != nil {
		return nil, err
	}
	// File bytes stay in the relay. Only validate the wire metadata here.
	if out.Size < 24 || out.ETag == "" || len(out.ETag) > 192 {
		return nil, ErrSource
	}
	return &Object{client: c, source: u.String(), etag: out.ETag, size: out.Size, iamGroupID: groupID, publicGroupID: publicID}, nil
}

func (o *Object) Upload(ctx context.Context, u *url.URL, headers map[string]string) error {
	if o != nil && o.iamGroupID != 0 {
		source, err := url.Parse(o.source)
		if err != nil || !o.client.iamAllowed(source, o.iamGroupID, true) {
			return ErrSource
		}
	}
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
	return o.transfer(ctx, "upload", u.String(), safe)
}

// VerifyRead is an operator-only check. No destination or video bytes are returned.
func (o *Object) VerifyRead(ctx context.Context) error {
	if o == nil || (o.iamGroupID <= 0 && o.publicGroupID <= 0) {
		return ErrSource
	}
	return o.transfer(ctx, "verify", "", nil)
}

func (o *Object) transfer(ctx context.Context, op, destination string, headers map[string]string) error {
	out, err := o.client.call(ctx, job{Op: op, Source: o.source, Size: o.size, ETag: o.etag, Destination: destination, Headers: headers, IAMGroupID: o.iamGroupID, PublicGroupID: o.publicGroupID})
	if err != nil {
		return err
	}
	digest, err := hex.DecodeString(out.Digest)
	if err != nil || len(digest) != 32 || out.Size != o.size || out.ETag != o.etag || out.Attempts < 1 || out.Attempts > 3 {
		return ErrWorker
	}
	return nil
}
