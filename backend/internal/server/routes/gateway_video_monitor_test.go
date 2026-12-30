//go:build unit

package routes

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/videotask"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestVideoSyncSharesAsyncQuotaAndProgress(t *testing.T) {
	h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{newOAuthVideoTestAccount(301, 1, nil)}, videoRouteOptions{urlHosts: []string{"cdn.example.org"}})
	cdn := new(videoCDN)
	h.handler.SetVideoTransportForTest(cdn)
	db := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: db.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	s := videotask.Store{Redis: client}
	h.handler.SetVideoTaskStore(s)
	require.NoError(t, s.SetLimit(t.Context(), "keys", 801, 1))
	_, lease, err := s.Start(t.Context(), videotask.Owner{UserID: 901, KeyID: 801, GroupID: 7100}, "", nil)
	require.NoError(t, err)
	limited := sendVideoURL(t, h, urlRequest)
	require.Equal(t, 429, limited.Code, limited.Body.String())
	require.Equal(t, "5", limited.Header().Get("Retry-After"))
	require.Contains(t, limited.Body.String(), "video_key_capacity")
	require.Zero(t, cdn.gets)
	require.NoError(t, lease.Finish(t.Context(), nil, nil))
	ok := sendVideoURL(t, h, urlRequest)
	require.Equal(t, 200, ok.Code, ok.Body.String())
	report, err := s.Report(t.Context())
	require.NoError(t, err)
	require.Len(t, report.Tasks, 2)
	for _, task := range report.Tasks {
		if task.Mode == "sync" {
			require.Equal(t, "completed", task.Status)
			require.Equal(t, "analyzing", task.Stage)
			require.Equal(t, int64(len(routeTestMP4Bytes())), task.Bytes)
			return
		}
	}
	t.Fatal("sync request was not recorded")
}
