//go:build unit

package openaivideo

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/videorelay"
	"github.com/stretchr/testify/require"
)

func TestPublicVideoRelayNeverFallsBack(t *testing.T) {
	dir := t.TempDir()
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	data, err := json.Marshal(map[string]any{"key": key, "endpoint": "https://relay.example.org/control", "hosts": []string{"demo.tos-cn-beijing.volces.com"}, "public_group_ids": []int64{42}})
	require.NoError(t, err)
	path := filepath.Join(dir, "relay.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	c, err := videorelay.Load(path)
	require.NoError(t, err)
	calls := 0
	c.SetTransportForTest(cdnTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "relay.example.org", r.URL.Host)
		return nil, errors.New("offline")
	}))
	d := NewDownloader([]string{"*"}, []int64{42}, dir)
	d.SetRelay(c)
	d.httpClient.Transport = cdnTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("attempted local download")
		return nil, nil
	})
	bad := int64(43)
	_, _, denied := d.Prepare(withURL(videoLink), &bad)
	require.Equal(t, disabledURL, denied)
	good := int64(42)
	_, _, denied = d.Prepare(withURL("https://demo.tos-cn-beijing.volces.com/movie.mp4"), &good)
	require.Equal(t, "video_iam_denied", denied.Code)
	input := testInput(t, d)
	require.Equal(t, good, input.relayGroupID)
	_, _, failure := d.Download(t.Context(), 1, input)
	require.Equal(t, "video_relay_unavailable", failure.Code)
	require.Equal(t, 1, calls)
	require.Empty(t, d.users)
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, files, 1)
}
