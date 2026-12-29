package openaivideo

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

var errBlockedAddress = errors.New("blocked video address")

// In addition to loopback, private and link-local addresses, exclude special
// use, CGNAT, benchmark, translation and documentation networks.
var specialNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}

func publicVideoIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	if ip.Is6() && ip.As16()[0]&0xe0 != 0x20 {
		return false
	}
	for _, prefix := range specialNetworks {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func (d *Downloader) allowedURL(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	// Internal TOS never uses the public downloader. Once the relay is
	// configured, public TOS must also pass the relay policy on every hop.
	if isTOS(u) && (d.relay != nil || strings.HasSuffix(host, ".ivolces.com")) {
		return false
	}
	if host == "" || strings.HasSuffix(host, ".") || strings.ContainsAny(host, "%\\") || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil && !publicVideoIP(ip) {
		return false
	}
	return slices.Contains(d.hosts, host) || slices.Contains(d.hosts, "*")
}

type idleConn struct{ net.Conn }

func (c idleConn) Read(p []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

type videoDialer struct {
	lookup func(context.Context, string, string) ([]netip.Addr, error)
	dial   func(context.Context, string, string) (net.Conn, error)
}

// Resolve each hop once, pin the numeric address and check the connected peer.
// The original URL host is retained for certificate validation and SNI.
func (d videoDialer) connect(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" {
		return nil, errBlockedAddress
	}
	ips, err := d.lookup(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if !publicVideoIP(ip) {
			return nil, errBlockedAddress
		}
	}
	if len(ips) == 0 {
		return nil, errBlockedAddress
	}
	for _, ip := range ips {
		conn, dialErr := d.dial(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if dialErr != nil {
			err = dialErr
			continue
		}
		peer, ok := conn.RemoteAddr().(*net.TCPAddr)
		if !ok || peer.AddrPort().Addr().Unmap() != ip.Unmap() {
			_ = conn.Close()
			return nil, errBlockedAddress
		}
		return idleConn{conn}, nil
	}
	return nil, err
}

func (d *Downloader) client() *http.Client {
	// A dedicated transport: no environment proxies, cookies or auth headers.
	dialer := videoDialer{lookup: net.DefaultResolver.LookupNetIP, dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext}
	return &http.Client{
		Transport: &http.Transport{
			DialContext: dialer.connect, DisableKeepAlives: true, DisableCompression: true,
			TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 3 || len(req.URL.String()) > 8192 || !d.allowedURL(req.URL) {
				return errBlockedAddress
			}
			// Discard the automatic Referer too: it may contain a signed query.
			clear(req.Header)
			req.Header.Set("Accept-Encoding", "identity")
			return nil
		},
	}
}
