package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVideoURLConfiguration(t *testing.T) {
	resetViperWithJWTSecret(t)
	path := filepath.Join(t.TempDir(), "video.yaml")
	t.Setenv("CONFIG_FILE", path)
	require.NoError(t, os.WriteFile(path, []byte("gateway:\n  codex_video_read_bridge_enabled: true\n"), 0600))
	cfg, err := Load()
	require.NoError(t, err)
	require.False(t, cfg.Gateway.CodexVideoURLEnabled)
	require.Empty(t, cfg.Gateway.CodexVideoURLAllowedHosts)
	require.NoError(t, os.WriteFile(path, []byte("gateway:\n  codex_video_url_enabled: true\n  codex_video_url_allowed_hosts: [cdn.example.org]\n  codex_video_url_group_ids: [42]\n"), 0600))
	cfg, err = Load()
	require.NoError(t, err)
	require.True(t, cfg.Gateway.CodexVideoURLEnabled)
	require.Equal(t, []int64{42}, cfg.Gateway.CodexVideoURLGroupIDs)
	require.Equal(t, []string{"cdn.example.org"}, cfg.Gateway.CodexVideoURLAllowedHosts)
	t.Setenv("GATEWAY_CODEX_VIDEO_URL_ENABLED", "false")
	t.Setenv("GATEWAY_CODEX_VIDEO_URL_ALLOWED_HOSTS", "cdn.example.org, media.example.org")
	t.Setenv("GATEWAY_CODEX_VIDEO_URL_GROUP_IDS", "21, 22")
	cfg, err = Load()
	require.NoError(t, err)
	require.False(t, cfg.Gateway.CodexVideoURLEnabled)
	require.Equal(t, []int64{21, 22}, cfg.Gateway.CodexVideoURLGroupIDs)
	require.Equal(t, []string{"cdn.example.org", "media.example.org"}, cfg.Gateway.CodexVideoURLAllowedHosts)
	t.Setenv("GATEWAY_CODEX_VIDEO_URL_GROUP_IDS", "-5")
	_, err = Load()
	require.Error(t, err)
}
