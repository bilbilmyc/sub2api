//go:build unit

package openaivideo

import "net/http"

// SetTransportForTest keeps route tests offline. Excluded from production.
func (d *Downloader) SetTransportForTest(rt http.RoundTripper) {
	d.httpClient.Transport = rt
}
