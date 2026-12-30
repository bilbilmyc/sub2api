package service

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/custom/quality/probe"
)

// PrepareQualityProbe uses the existing account-test transport without its
// result handling (rate-limit writes, error state, automatic recovery).
func (s *AccountTestService) PrepareQualityProbe(ctx context.Context, id int64) (probe.Target, error) {
	invalid := errors.New("account unavailable for quality test")
	if s == nil || s.accountRepo == nil || id < 1 {
		return probe.Target{}, invalid
	}
	a, err := s.accountRepo.GetByID(ctx, id)
	if err != nil || a == nil || a.ID != id || !a.IsOpenAIOAuth() || a.IsCredentialShadow() || a.IsOpenAIAgentIdentity() ||
		!a.IsSchedulableForModelWithContext(ctx, probe.Model) || !a.IsModelSupported(probe.Model) ||
		normalizeOpenAIModelForUpstream(a, a.GetMappedModel(probe.Model)) != probe.Model ||
		a.IsOpenAITokenExpired() || a.GetOpenAIAccessToken() == "" || a.GetChatGPTAccountID() == "" {
		return probe.Target{}, invalid
	}
	target := probe.Target{Account: a.ID, Identity: a.GetChatGPTAccountID()}
	var proxyURL string
	if a.ProxyID != nil {
		if a.Proxy == nil || a.Proxy.ID != *a.ProxyID || !a.Proxy.IsActive() || a.Proxy.IsExpired(time.Now()) {
			return probe.Target{}, invalid
		}
		target.Proxy = *a.ProxyID
		proxyURL = a.Proxy.URL()
	}
	target.Send = func(call context.Context, body []byte) (*http.Response, error) {
		req, err := http.NewRequestWithContext(WithHTTPUpstreamProfile(call, HTTPUpstreamProfileOpenAI), http.MethodPost, chatgptCodexAPIURL, bytes.NewReader(body))
		if err != nil {
			return nil, invalid
		}
		req.Host = "chatgpt.com"
		h := req.Header
		h.Set("Content-Type", "application/json")
		h.Set("Accept", "text/event-stream")
		h.Set("OpenAI-Beta", "responses=experimental")
		h.Set("Authorization", "Bearer "+a.GetOpenAIAccessToken())
		ua := a.GetOpenAIUserAgent()
		identity := resolveCodexOutboundIdentity(ua)
		h.Set("Originator", identity.originator)
		h.Set("User-Agent", identity.userAgent)
		h.Set("Version", identity.version)
		setOpenAIChatGPTAccountHeaders(h, a)
		enforceCodexIdentityHeadersWithUA(h, ua)
		a.ApplyHeaderOverrides(req.Context(), h)
		if h.Get("Authorization") != "Bearer "+a.GetOpenAIAccessToken() || h.Get("ChatGPT-Account-Id") != a.GetChatGPTAccountID() {
			return nil, invalid
		}
		return s.doOpenAIAccountTestUpstream(req, proxyURL, a, true)
	}
	return target, nil
}
