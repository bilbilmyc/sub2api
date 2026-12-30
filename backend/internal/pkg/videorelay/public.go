package videorelay

import (
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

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

// PublicVideoIP checks literals locally. The relay rechecks DNS and socket peers.
func PublicVideoIP(ip netip.Addr) bool {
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

// AllOpenAIGroups enables automatic admission for verified OpenAI groups.
// It never grants role-based access to unsigned TOS objects.
func (c *Client) AllOpenAIGroups() bool { return c != nil && c.allOpenAI }

// PublicEnabled disables any local download fallback for generic URLs.
// TOS paths remain governed by signed host or IAM rules.
func (c *Client) PublicEnabled() bool { return c != nil && (c.allOpenAI || len(c.publicGroups) > 0) }

func (c *Client) AllowsPublic(u *url.URL, groupID int64) bool {
	if !c.PublicEnabled() || groupID <= 0 || (!c.allOpenAI && !slices.Contains(c.publicGroups, groupID)) ||
		u == nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" ||
		strings.HasSuffix(u.Host, ":") || len(u.String()) > 8192 || strings.ContainsAny(u.String(), "\\\r\n") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	h := strings.ToLower(u.Hostname())
	if h == "" || strings.HasSuffix(h, ".") || strings.ContainsAny(h, "%\\") ||
		strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".ivolces.com") ||
		(strings.Contains(h, ".tos-") && strings.HasSuffix(h, ".volces.com")) {
		return false
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return PublicVideoIP(ip)
	}
	return strings.Contains(h, ".") && !strings.Contains(h, ":")
}
