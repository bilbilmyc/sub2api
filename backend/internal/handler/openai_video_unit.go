//go:build unit

package handler

import "net/http"

func (h *OpenAIGatewayHandler) SetVideoTransportForTest(rt http.RoundTripper) {
	h.videoDownloader.SetTransportForTest(rt)
}
