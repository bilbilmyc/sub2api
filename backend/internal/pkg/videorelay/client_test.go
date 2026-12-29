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

func TestVideoRelayAuthenticatedReceipt(t *testing.T) {
	const size = 112 << 20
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
		out := result{Status: "ok", Size: size, ETag: "v1", Attempts: 1}
		switch j.Op {
		case "inspect":
			if !strings.Contains(j.Source, "private-marker") {
				t.Error("source absent")
			}
			if strings.Contains(j.Source, "big.mp4") {
				out.Size = MaxBytes + 1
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
		reply, _ := json.Marshal(wire{c.cipher.Seal(n, n, data, append([]byte(protocol+"/reply/"), nonce...))})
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
	dst.Path = "/bad.mp4"
	require.ErrorIs(t, obj.Upload(t.Context(), dst, headers), ErrWorker)
	_, err = c.Inspect(t.Context(), source("big.mp4"))
	require.ErrorIs(t, err, ErrLarge)
	_, err = c.Inspect(t.Context(), source("missing.mp4"))
	require.ErrorIs(t, err, ErrSource)
	require.NoError(t, c.Health(t.Context()))
	require.ErrorIs(t, c.Health(t.Context()), ErrWorker, "a valid receipt cannot be replayed for a new request")
}
