package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/custom/quality/probe"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type qualityRepoStub struct {
	AccountRepository
	account *Account
}

func (r qualityRepoStub) GetByID(context.Context, int64) (*Account, error) { return r.account, nil }

type qualityTransportStub struct {
	HTTPUpstream
	t     *testing.T
	calls int
}

func (d *qualityTransportStub) DoWithTLS(req *http.Request, proxy string, id int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	d.calls++
	require.Equal(d.t, int64(35), id)
	require.Equal(d.t, "http://127.0.0.1:9999", proxy)
	require.Equal(d.t, chatgptCodexAPIURL, req.URL.String())
	require.Equal(d.t, "Bearer dummy", req.Header.Get("Authorization"))
	require.Equal(d.t, "account-test", req.Header.Get("chatgpt-account-id"))
	data, err := io.ReadAll(req.Body)
	require.NoError(d.t, err)
	require.Contains(d.t, string(data), "synthetic")
	return &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader("private"))}, nil
}
func TestQualityPinnedTransport(t *testing.T) {
	proxyID := int64(5)
	a := &Account{ID: 35, Platform: PlatformOpenAI, Status: StatusActive, Type: AccountTypeOAuth, Schedulable: true, ProxyID: &proxyID, Proxy: &Proxy{ID: 5, Status: StatusActive, Protocol: "http", Host: "127.0.0.1", Port: 9999},
		Credentials: map[string]any{"access_token": "dummy", "chatgpt_account_id": "account-test", "model_mapping": map[string]any{probe.Model: probe.Model}}}
	d := &qualityTransportStub{t: t}
	svc := &AccountTestService{accountRepo: qualityRepoStub{account: a}, httpUpstream: d}
	ctx := context.Background()
	target, err := svc.PrepareQualityProbe(ctx, 35)
	require.NoError(t, err)
	r := probe.Execute(ctx, target.Account, target.Proxy, "synthetic", target.Send)
	require.Equal(t, 1, d.calls)
	require.Equal(t, "http_429", r.Status)
	require.Empty(t, r.Answer)
	_, err = svc.PrepareQualityProbe(ctx, 18)
	require.Error(t, err)
	a.Proxy = nil
	_, err = svc.PrepareQualityProbe(ctx, 35)
	require.Error(t, err)
	a.ProxyID = nil
	a.Schedulable = false
	_, err = svc.PrepareQualityProbe(ctx, 35)
	require.Error(t, err)
}
