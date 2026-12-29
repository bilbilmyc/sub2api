//go:build unit

package videorelay

import "net/http"

// SetTransportForTest keeps the authenticated gateway tests offline.
func (c *Client) SetTransportForTest(rt http.RoundTripper) {
	c.http.Transport = rt
}
