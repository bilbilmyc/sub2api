//go:build unit

package routes

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/videorelay"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const relayBucket = "demo.tos-cn-beijing.ivolces.com"

type relayTransport struct {
	t          *testing.T
	cipher     cipher.AEAD
	iam        bool
	public     bool
	operations []string
	broken     bool
}

func (rt *relayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t := rt.t
	body, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.NoError(t, req.Body.Close())
	require.Less(t, len(body), 4096)
	require.NotContains(t, string(body), "private-marker")
	require.Empty(t, req.Header.Get("Authorization"))
	require.Empty(t, req.Header.Get("Cookie"))
	require.Equal(t, rt.iam, gjson.GetBytes(body, "iam").Bool())
	box, err := base64.StdEncoding.DecodeString(gjson.GetBytes(body, "box").String())
	require.NoError(t, err)
	job, err := rt.cipher.Open(nil, box[:12], box[12:], []byte("sub2-video-v1"))
	require.NoError(t, err)
	require.Contains(t, gjson.GetBytes(job, "source").String(), "private-marker")
	if rt.public {
		require.Equal(t, int64(7100), gjson.GetBytes(job, "public_group_id").Int())
		require.Equal(t, "openai", gjson.GetBytes(job, "public_platform").String())
	} else {
		require.False(t, gjson.GetBytes(job, "public_platform").Exists())
		require.False(t, gjson.GetBytes(job, "public_group_id").Exists())
	}
	if rt.iam {
		require.Equal(t, int64(7100), gjson.GetBytes(job, "iam_group_id").Int())
		require.NotContains(t, gjson.GetBytes(job, "source").String(), "?")
	} else {
		require.False(t, gjson.GetBytes(job, "iam_group_id").Exists())
	}
	op := gjson.GetBytes(job, "op").String()
	rt.operations = append(rt.operations, op)
	result := map[string]any{"status": "ok", "size": 120085495, "attempts": 1, "etag": "version1"}
	if op == "upload" {
		require.Equal(t, int64(120085495), gjson.GetBytes(job, "size").Int())
		require.Equal(t, "version1", gjson.GetBytes(job, "etag").String())
		require.Contains(t, gjson.GetBytes(job, "destination").String(), "upload.blob.core.windows.net")
		if !rt.broken {
			result["sha256"] = strings.Repeat("ab", 32)
		}
	}
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce)
	reply, err := json.Marshal(map[string][]byte{"box": rt.cipher.Seal(nonce, nonce, raw, append([]byte("sub2-video-v1/reply/"), box[:12]...))})
	require.NoError(t, err)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(reply)), Header: http.Header{}}, nil
}

func TestVideoRelayIAMGroup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		group  int64
		path   string
		verify bool
		code   int
	}{
		{"approved", 7100, "private-marker/clip.mp4", false, 200},
		{"wrong key group", 7101, "private-marker/clip.mp4", false, 403},
		{"sibling prefix", 7100, "private-marker-other/clip.mp4", false, 403},
		{"diagnostic only", 7100, "private-marker/clip.mp4", true, 403},
		{"empty signature", 7100, "private-marker/clip.mp4?X-Tos-Signature=", false, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, iamKey := make([]byte, 32), make([]byte, 32)
			_, _ = rand.Read(key)
			_, _ = rand.Read(iamKey)
			cfg, err := json.Marshal(map[string]any{
				"endpoint": "https://relay.example.org/transfer", "hosts": []string{relayBucket},
				"key": key, "iam_key": iamKey,
				"iam_rules": []map[string]any{{"group_id": tc.group, "bucket": "demo", "prefix": "private-marker/", "verify_only": tc.verify}},
			})
			require.NoError(t, err)
			path := filepath.Join(t.TempDir(), "relay.json")
			require.NoError(t, os.WriteFile(path, cfg, 0600))
			relay, err := videorelay.Load(path)
			require.NoError(t, err)
			block, err := aes.NewCipher(iamKey)
			require.NoError(t, err)
			aead, err := cipher.NewGCM(block)
			require.NoError(t, err)
			rt := &relayTransport{t: t, cipher: aead, iam: true}
			relay.SetTransportForTest(rt)
			h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{newOAuthVideoTestAccount(301, 1, nil)}, videoRouteOptions{urlHosts: []string{"*"}, relay: relay})
			cdn := new(videoCDN)
			h.handler.SetVideoTransportForTest(cdn)
			body := strings.Replace(urlRequest, "cdn.example.org/demo.mp4?sig=private-marker", relayBucket+"/"+tc.path, 1)
			w := sendVideoURL(t, h, body)
			require.Equal(t, tc.code, w.Code, w.Body.String())
			require.Zero(t, cdn.gets)
			if tc.code != 200 {
				require.Empty(t, rt.operations)
				require.Empty(t, h.upstream.snapshot())
				return
			}
			require.Equal(t, []string{"inspect", "upload"}, rt.operations)
			require.Contains(t, w.Body.String(), "Video verified on account 301")
			for _, call := range h.upstream.snapshot() {
				require.NotEqual(t, http.MethodPut, call.method)
				require.NotContains(t, string(call.body), relayBucket)
			}
		})
	}
}

func TestVideoRelayRoute(t *testing.T) {
	for _, tc := range []struct {
		name   string
		broken bool
		signed bool
		code   int
	}{
		{"complete", false, true, 200}, {"invalid receipt", true, true, 502}, {"no fallback", false, false, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := make([]byte, 32)
			_, _ = rand.Read(key)
			block, err := aes.NewCipher(key)
			require.NoError(t, err)
			aead, err := cipher.NewGCM(block)
			require.NoError(t, err)
			rt := &relayTransport{t: t, cipher: aead, broken: tc.broken}
			path := filepath.Join(t.TempDir(), "relay.json")
			cfg, err := json.Marshal(map[string]any{"endpoint": "https://relay.example.org/transfer", "hosts": []string{relayBucket}, "key": base64.StdEncoding.EncodeToString(key)})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, cfg, 0600))
			relay, err := videorelay.Load(path)
			require.NoError(t, err)
			relay.SetTransportForTest(rt)
			accounts := []service.Account{newOAuthVideoTestAccount(301, 1, nil), newOAuthVideoTestAccount(302, 2, nil)}
			h := newVideoRouteHarness(t, true, service.PlatformOpenAI, accounts, videoRouteOptions{urlHosts: []string{"*"}, relay: relay})
			cdn := new(videoCDN)
			h.handler.SetVideoTransportForTest(cdn)
			body := strings.Replace(urlRequest, "cdn.example.org", relayBucket, 1)
			if tc.signed {
				body = strings.Replace(body, "?sig=", "?X-Tos-Signature=", 1)
			}
			w := sendVideoURL(t, h, body)
			require.Equal(t, tc.code, w.Code, w.Body.String())
			require.Zero(t, cdn.gets)
			calls := h.upstream.snapshot()
			if !tc.signed {
				require.Empty(t, calls)
				require.Empty(t, rt.operations)
				return
			}
			require.Equal(t, []string{"inspect", "upload"}, rt.operations)
			var created, confirmed int
			for _, call := range calls {
				require.NotEqual(t, "PUT", call.method)
				require.Equal(t, int64(301), call.accountID)
				if strings.HasSuffix(call.url, "/backend-api/files") {
					require.Equal(t, int64(120085495), gjson.GetBytes(call.body, "file_size").Int())
					created++
				}
				if strings.HasSuffix(call.url, "/uploaded") {
					confirmed++
				}
			}
			require.Equal(t, 1, created)
			if tc.broken {
				require.Zero(t, confirmed)
			} else {
				require.Equal(t, 1, confirmed)
				require.Contains(t, w.Body.String(), "Video verified on account 301")
			}
		})
	}
}

func TestVideoRelayAutomaticOpenAIGroups(t *testing.T) {
	for _, tc := range []struct {
		name, link string
		code       int
		public     bool
	}{
		{"public", "cdn.example.org/clip.mp4?sig=private-marker", 200, true},
		{"signed", relayBucket + "/private-marker.mp4?X-Tos-Signature=valid", 200, false},
		{"private", relayBucket + "/private-marker.mp4", 403, false},
		{"invalid signed", relayBucket + "/private-marker.mp4?X-Tos-Signature=", 400, false},
		{"unknown signed", "unknown.tos-cn-beijing.volces.com/private-marker.mp4?X-Tos-Signature=valid", 400, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, iamKey := make([]byte, 32), make([]byte, 32)
			_, _ = rand.Read(key)
			_, _ = rand.Read(iamKey)
			block, err := aes.NewCipher(key)
			require.NoError(t, err)
			aead, err := cipher.NewGCM(block)
			require.NoError(t, err)
			rt := &relayTransport{t: t, cipher: aead, public: tc.public}
			// Even if the role policy is accidentally broader, the explicit
			// gateway list must also allow the caller for unsigned access.
			cfg, err := json.Marshal(map[string]any{
				"endpoint": "https://relay.example.org/transfer", "hosts": []string{relayBucket},
				"key": key, "iam_key": iamKey, "public_all_openai_groups": true,
				"public_group_ids": []int64{14}, "iam_rules": []map[string]any{{"group_id": 7100, "bucket": "demo"}},
			})
			require.NoError(t, err)
			path := filepath.Join(t.TempDir(), "relay.json")
			require.NoError(t, os.WriteFile(path, cfg, 0600))
			relay, err := videorelay.Load(path)
			require.NoError(t, err)
			relay.SetTransportForTest(rt)
			h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{newOAuthVideoTestAccount(301, 1, nil)}, videoRouteOptions{urlGroups: []int64{14}, relay: relay})
			w := sendVideoURL(t, h, strings.Replace(urlRequest, "cdn.example.org/demo.mp4?sig=private-marker", tc.link, 1))
			require.Equal(t, tc.code, w.Code, w.Body.String())
			if tc.code == 200 {
				require.Equal(t, []string{"inspect", "upload"}, rt.operations)
				require.Contains(t, w.Body.String(), "Video verified on account 301")
			} else {
				require.Empty(t, rt.operations)
				require.Empty(t, h.upstream.snapshot())
			}
		})
	}
}
