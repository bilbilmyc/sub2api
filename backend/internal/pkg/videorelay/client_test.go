package videorelay

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const testHost = "demo.tos-cn-beijing.ivolces.com"

func configFile(t *testing.T, endpoint, host string) string {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	data, err := json.Marshal(map[string]any{"endpoint": endpoint, "hosts": []string{host}, "key": base64.StdEncoding.EncodeToString(key)})
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "relay.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	return path
}

func TestVideoRelayPolicy(t *testing.T) {
	const endpoint = "https://relay.example.org/jobs"
	for _, path := range []string{configFile(t, "http://relay.example.org/jobs", testHost), configFile(t, endpoint, "*"), configFile(t, endpoint, "localhost"), configFile(t, endpoint+"?key=secret", testHost)} {
		_, err := Load(path)
		require.ErrorIs(t, err, ErrConfig)
	}
	path := configFile(t, endpoint, testHost)
	c, err := Load(path)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(path, 0644))
	_, err = Load(path)
	require.ErrorIs(t, err, ErrConfig)
	for _, raw := range []string{"https://" + testHost + "/test.mp4", "http://" + testHost + "/test.mp4?X-Tos-Signature=x", "https://" + testHost + ".example.org/test.mp4?X-Tos-Signature=x", "https://user@" + testHost + "/file?X-Tos-Signature=x", "https://" + testHost + ":8080/file?X-Tos-Signature=x"} {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		require.False(t, c.Allows(u))
	}
	require.ErrorIs(t, (&Object{client: c}).Upload(t.Context(), &url.URL{Scheme: "https", Host: "example.org", RawQuery: "sig=x"}, nil), ErrWorker)
}

func TestVideoRelayIAMPolicy(t *testing.T) {
	path := configFile(t, "https://relay.example.org/jobs", testHost)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var cfg map[string]any
	require.NoError(t, json.Unmarshal(raw, &cfg))
	load := func() (*Client, error) {
		data, err := json.Marshal(cfg)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, data, 0600))
		return Load(path)
	}
	cfg["iam_rules"] = []iamRule{{GroupID: 51, Bucket: "demo", Prefix: "movies/"}, {GroupID: 52, Bucket: "demo", Object: "movies/片段 1.mp4", VerifyOnly: true}, {GroupID: 53, Bucket: "demo", Until: 1}}
	_, err = load()
	require.ErrorIs(t, err, ErrConfig)
	cfg["iam_key"] = cfg["key"]
	_, err = load()
	require.ErrorIs(t, err, ErrConfig)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	cfg["iam_key"] = key
	c, err := load()
	require.NoError(t, err)
	base := "https://" + testHost + "/"
	u, err := url.Parse(base + "movies/片段%201.mp4")
	require.NoError(t, err)
	require.True(t, c.AllowsIAMUpload(u, 51))
	require.False(t, c.Allows(u))
	require.True(t, c.AllowsIAM(u, 52))
	require.False(t, c.AllowsIAMUpload(u, 52))
	require.False(t, c.AllowsIAM(u, 53))
	require.False(t, c.AllowsIAM(u, 0))
	other, _ := url.Parse(base + "movies/other.mp4")
	require.False(t, c.AllowsIAM(other, 52))
	for _, suffix := range []string{"movies/bad.mp4?", "movies/bad.mp4?X-Tos-Signature=expired", "movies/bad.mp4?x=1", "movies/../x.mp4", "movies/%2E%2e/x.mp4", "movies/a%2fb.mp4", "movies/a%252fb.mp4", "movies/test.txt", "movies/a%00.mp4", "movies/a%5Cb.mp4", "movies//a.mp4", "movies/a.mp4#f", "movies-other/a.mp4"} {
		target, err := url.Parse(base + suffix)
		require.NoError(t, err)
		require.False(t, c.AllowsIAM(target, 51), suffix)
	}
	cfg["iam_rules"] = []iamRule{{GroupID: 54, OwnerID: "12345678"}}
	c, err = load()
	require.NoError(t, err)
	fresh, _ := url.Parse("https://new-bucket.tos-cn-guangzhou.volces.com/subdir/test.MP4")
	require.True(t, c.AllowsIAMUpload(fresh, 54))
	require.False(t, c.AllowsIAMUpload(fresh, 51))
	require.False(t, c.Allows(fresh))
	for _, rawURL := range []string{
		fresh.String() + "?X-Tos-Signature=stale",
		"https://demo.tos-cn-beijing.volces.com.other.com/a.mp4",
		"https://demo.tos-cn-beijing.volces.com:443/a.mp4",
		"https://demo.tos-cn-beijing.volces.com/%2e%2e/a.mp4",
		"https://demo.tos-cn-beijing.volces.com/a.txt",
		"https://demo.tos-cn-beijing.volces.com/a%2fb.mp4",
	} {
		target, parseErr := url.Parse(rawURL)
		require.NoError(t, parseErr)
		require.False(t, c.AllowsIAMUpload(target, 54), rawURL)
		require.False(t, c.Allows(target), rawURL)
	}
	for _, rule := range []iamRule{
		{Bucket: "demo"}, {GroupID: 1, Bucket: "unknown"}, {GroupID: 2, Bucket: "demo", Prefix: "movies"}, {GroupID: 3, Bucket: "demo", Prefix: "movies/", Object: "other.mp4"},
		{GroupID: 54, OwnerID: "*"}, {GroupID: 54, OwnerID: "12345678", Bucket: "demo"}, {GroupID: 54},
	} {
		cfg["iam_rules"] = []iamRule{rule}
		_, err := load()
		require.ErrorIs(t, err, ErrConfig)
	}
}

func TestVideoRelayAuthenticatedReceipt(t *testing.T) {
	const size int64 = (5 << 30) + 17
	var c *Client
	var previous []byte
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || strings.Contains(string(b), "private-marker") || r.Method != "POST" || r.Header.Get("Authorization") != "" {
			t.Error("invalid control request")
			return
		}
		var msg wire
		if json.Unmarshal(b, &msg) != nil || len(msg.Box) < 28 {
			t.Error("invalid envelope")
			return
		}
		nonce := msg.Box[:12]
		plain, err := c.cipher.Open(nil, nonce, msg.Box[12:], []byte(protocol))
		var j job
		if err != nil || json.Unmarshal(plain, &j) != nil || j.Expires <= time.Now().Unix() || j.Expires > time.Now().Unix()+61 {
			t.Error("invalid job")
			return
		}
		if strings.Contains(j.Source, "files.example.org") && (j.PublicGroupID != 42 || j.IAMGroupID != 0 || msg.IAM) {
			t.Error("public group or key mismatch")
		}
		out := result{Status: "ok", Size: size, ETag: "v1", Attempts: 1}
		switch j.Op {
		case "inspect":
			if !strings.Contains(j.Source, "private-marker") {
				t.Error("source absent")
			}
			if strings.Contains(j.Source, "big.mp4") {
				out.Status = "too_large" // Older workers can still enforce their own limit.
			}
			if strings.Contains(j.Source, "storage.mp4") {
				out.Status = "storage_exhausted"
			}
			if strings.Contains(j.Source, "missing.mp4") {
				out.Status = "invalid_source"
			}
		case "upload":
			if j.Size != size || j.ETag != "v1" || len(j.Headers) != 1 || j.Headers["x-ms-version"] != "v" || !strings.Contains(j.Destination, "private-marker") {
				t.Error("incorrect destination headers or metadata")
			}
			out.Digest = strings.Repeat("ab", 32)
			if strings.Contains(j.Destination, "bad.mp4") {
				out.Size--
			}
		case "health":
			if previous != nil {
				_, _ = w.Write(previous)
				return
			}
			out.HTTPStatus = 400
		default:
			t.Error("unexpected operation")
			return
		}
		data, _ := json.Marshal(out)
		n := make([]byte, 12)
		_, _ = rand.Read(n)
		reply, _ := json.Marshal(wire{Box: c.cipher.Seal(n, n, data, append([]byte(protocol+"/reply/"), nonce...))})
		if j.Op == "health" {
			previous = reply
		}
		_, _ = w.Write(reply)
	}))
	defer server.Close()
	var err error
	c, err = Load(configFile(t, server.URL+"/jobs", testHost))
	require.NoError(t, err)
	c.http.Transport = server.Client().Transport
	source := func(name string) *url.URL {
		return &url.URL{Scheme: "https", Host: testHost, Path: "/" + name, RawQuery: "X-Tos-Signature=private-marker"}
	}
	obj, err := c.Inspect(t.Context(), source("demo.mp4"))
	require.NoError(t, err)
	require.EqualValues(t, size, obj.Size())
	dst, _ := url.Parse("https://upload.oaiusercontent.com/clip.mp4?sig=private-marker")
	headers := map[string]string{"Authorization": "omit", "Cookie": "omit", "X-Ms-Version": "v"}
	require.NoError(t, obj.Upload(t.Context(), dst, headers))
	c.publicGroups = []int64{42}
	pub, _ := url.Parse("https://files.example.org/clip?token=private-marker")
	publicObject, err := c.InspectForGroup(t.Context(), pub, 42)
	require.NoError(t, err)
	require.NoError(t, publicObject.Upload(t.Context(), dst, headers))
	dst.Path = "/bad.mp4"
	require.ErrorIs(t, obj.Upload(t.Context(), dst, headers), ErrWorker)
	_, err = c.Inspect(t.Context(), source("big.mp4"))
	require.ErrorIs(t, err, ErrLarge)
	_, err = c.Inspect(t.Context(), source("storage.mp4"))
	require.ErrorIs(t, err, ErrStorage)
	_, err = c.Inspect(t.Context(), source("missing.mp4"))
	require.ErrorIs(t, err, ErrSource)
	require.NoError(t, c.Health(t.Context()))
	require.ErrorIs(t, c.Health(t.Context()), ErrWorker, "a valid receipt cannot be replayed for a new request")
}

func TestPublicRelayPolicy(t *testing.T) {
	path := configFile(t, "https://relay.example.org/jobs", testHost)
	cfg := map[string]any{}
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &cfg))
	load := func(ids []int64) (*Client, error) {
		cfg["public_group_ids"] = ids
		body, e := json.Marshal(cfg)
		require.NoError(t, e)
		require.NoError(t, os.WriteFile(path, body, 0600))
		return Load(path)
	}
	u, err := url.Parse("https://files.example.org:8443/movie?token=test")
	require.NoError(t, err)
	c, err := Load(path)
	require.NoError(t, err)
	require.False(t, c.AllowsPublic(u, 42))
	_, err = load([]int64{0, 42})
	require.ErrorIs(t, err, ErrConfig)
	c, err = load([]int64{42})
	require.NoError(t, err)
	require.True(t, c.AllowsPublic(u, 42))
	require.False(t, c.AllowsPublic(u, 43))
	cfg["public_all_openai_groups"] = "true"
	_, err = load([]int64{42})
	require.ErrorIs(t, err, ErrConfig)
	cfg["public_all_openai_groups"] = true
	c, err = load([]int64{42})
	require.NoError(t, err)
	require.True(t, c.AllowsPublic(u, 43))
	require.True(t, c.AllowsPublic(u, 1000001))
	require.False(t, c.AllowsPublic(u, -1))
	require.False(t, c.AllowsPublic(u, 0))
	require.False(t, c.Allows(u))
	for _, raw := range []string{"http://files.example.org/a", "https://user@foo.org/a", "https://demo.local/a", "https://foo.example.org/a#secret", "https://files.example.org:65536/a", "https://10.0.0.2/a", "https://[::1]/a", "https://169.254.169.254/a", "https://a.tos-cn-beijing.volces.com/x.mp4", "https://a.tos-cn-beijing.ivolces.com/x.mp4", "https://a.tos-cn-beijing.volces.com/x?X-Tos-Signature=bad"} {
		target, e := url.Parse(raw)
		require.NoError(t, e)
		require.False(t, c.AllowsPublic(target, 42), raw)
	}
}
