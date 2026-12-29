//go:build unit

package routes

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const urlRequest = `{"model":"gpt-6.3-astra","stream":false,"tools":[{"type":"video_read","execution":"server"}],"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"server","video_url":"https://cdn.example.org/demo.mp4?sig=private-marker"},{"type":"input_text","text":"Verify frames."}]}]}`

type videoCDN struct{ gets int }

func (v *videoCDN) RoundTrip(req *http.Request) (*http.Response, error) {
	v.gets++
	if req.Method != http.MethodGet || req.URL.Query().Get("sig") != "private-marker" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
		return nil, io.ErrUnexpectedEOF
	}
	data := routeTestMP4Bytes()
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data)), Header: http.Header{}}, nil
}

func sendVideoURL(t *testing.T, h *videoRouteHarness, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer sk-video-alice")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Cookie", "session=do-not-forward")
	h.router.ServeHTTP(w, r)
	require.NotContains(t, w.Body.String(), "private-marker")
	for _, call := range h.upstream.snapshot() {
		require.NotContains(t, string(call.body), "private-marker")
		require.NotContains(t, string(call.body), "video_url")
	}
	files, err := os.ReadDir(h.cfg.Gateway.CodexVideoURLTempDir)
	require.NoError(t, err)
	require.Empty(t, files)
	return w
}

func TestVideoURLOAuthFailoverOneDownload(t *testing.T) {
	accounts := []service.Account{newOAuthVideoTestAccount(301, 1, nil), newOAuthVideoTestAccount(302, 2, nil)}
	h := newVideoRouteHarness(t, true, service.PlatformOpenAI, accounts, videoRouteOptions{urlHosts: []string{"cdn.example.org"}})
	cdn := new(videoCDN)
	h.handler.SetVideoTransportForTest(cdn)
	var uploads int
	h.upstream.customReply = func(id int64, r *http.Request, b []byte) *http.Response {
		if id == 301 && r.URL.Path == "/backend-api/files" {
			return &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited"}}`))}
		}
		if r.Method == "PUT" {
			uploads++
			require.Equal(t, int64(len(b)), r.ContentLength)
			require.Equal(t, routeTestMP4Bytes(), b)
		}
		return nil
	}
	w := sendVideoURL(t, h, urlRequest)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, "video_read_call", gjson.Get(w.Body.String(), "output.0.type").String())
	require.Contains(t, w.Body.String(), "Video verified on account 302")
	require.Equal(t, int64(301), h.upstream.snapshot()[0].accountID)
	require.Equal(t, 1, cdn.gets)
	require.Equal(t, 1, uploads)
}

func TestVideoURLAPIKeyRelay(t *testing.T) {
	relay := service.Account{ID: 8701, Name: "relay", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 4, Priority: 1, GroupIDs: []int64{7100},
		Credentials: map[string]any{"api_key": "sk-video-alice", "base_url": "https://upstream-sub2api.internal/v1"},
		Extra:       map[string]any{service.CodexVideoReadBridgeExtraKey: true}}
	next := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{newOAuthVideoTestAccount(8801, 1, nil)})
	h := newVideoRouteHarness(t, false, service.PlatformOpenAI, []service.Account{relay}, videoRouteOptions{urlHosts: []string{"cdn.example.org"}})
	cdn := new(videoCDN)
	h.handler.SetVideoTransportForTest(cdn)
	var paths []string
	h.upstream.customReply = func(_ int64, r *http.Request, b []byte) *http.Response {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/v1/files" {
			require.Equal(t, int64(len(b)), r.ContentLength)
			require.Contains(t, string(b), string(routeTestMP4Bytes()))
			again, err := r.GetBody()
			require.NoError(t, err)
			defer func() { _ = again.Close() }()
			replay, err := io.ReadAll(again)
			require.NoError(t, err)
			require.Equal(t, b, replay)
		}
		fwd := httptest.NewRequest(r.Method, r.URL.RequestURI(), bytes.NewReader(b))
		fwd.Header = r.Header.Clone()
		rr := httptest.NewRecorder()
		next.router.ServeHTTP(rr, fwd)
		return rr.Result()
	}
	w := sendVideoURL(t, h, urlRequest)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "Video verified on account 8801")
	require.Equal(t, 1, cdn.gets)
	require.Len(t, paths, 3)
	require.Equal(t, []string{"POST /v1/files", "POST /v1/responses"}, paths[:2])
	require.True(t, strings.HasPrefix(paths[2], "DELETE /v1/files/file-"))
}

func TestVideoURLRejectBeforeDownload(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		enabled, bridge, balance bool
		body                     string
		code                     int
	}{
		{"disabled", false, true, true, urlRequest, 403},
		{"bridge off", true, false, true, urlRequest, 403},
		{"insufficient balance", true, true, false, urlRequest, 403},
		{"stream", true, true, true, strings.Replace(urlRequest, "false", "true", 1), 400},
		{"invalid host", true, true, true, strings.Replace(urlRequest, "cdn.example.org", "192.168.1.1", 1), 400},
		{"both fields", true, true, true, strings.Replace(urlRequest, `"video_url"`, `"file_id":"file-123","video_url"`, 1), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := videoRouteOptions{}
			if tc.enabled {
				opts.urlHosts = []string{"cdn.example.org"}
			}
			h := newVideoRouteHarness(t, tc.bridge, service.PlatformOpenAI, []service.Account{newOAuthVideoTestAccount(301, 1, nil)}, opts)
			cdn := new(videoCDN)
			if tc.enabled {
				h.handler.SetVideoTransportForTest(cdn)
			}
			if !tc.balance {
				h.apiKeyRepo.setBalance("sk-video-alice", 0)
			}
			w := sendVideoURL(t, h, tc.body)
			require.Equal(t, tc.code, w.Code, w.Body.String())
			require.Zero(t, cdn.gets)
			require.Empty(t, h.upstream.snapshot())
		})
	}
}
