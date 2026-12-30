// Package outbound builds the HTTP clients TidyDAV uses to reach servers a user
// configured (calendar sources, DAV endpoints, notification targets).
//
// Every such request is attacker-influenced by definition, so they all share one
// policy: when private targets are disallowed, the client refuses to connect to
// loopback, private, link-local and CGNAT addresses.
package outbound

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Policy says which non-public destinations a client may connect to.
type Policy struct {
	// AllowPrivate lifts the restriction for every destination.
	AllowPrivate bool
	// PrivateHosts lists "host:port" destinations that may resolve to a
	// non-public address even when AllowPrivate is false, e.g. the operator's own
	// Nextcloud behind split-horizon DNS. Entries come from ParsePrivateHosts.
	PrivateHosts []string
}

// permits reports whether host:port is on the list of trusted private hosts.
func (p Policy) permits(host, port string) bool {
	return slices.Contains(p.PrivateHosts, net.JoinHostPort(normalizeHost(host), port))
}

func normalizeHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// ParsePrivateHosts validates "host" and "host:port" entries. Without a port only
// 443 is meant, so trusting a reverse proxy does not open its admin port too.
func ParsePrivateHosts(entries []string) ([]string, error) {
	var hosts []string
	for _, entry := range entries {
		host, port := entry, "443"
		if strings.Contains(entry, ":") {
			var err error
			if host, port, err = net.SplitHostPort(entry); err != nil {
				return nil, fmt.Errorf("%q is not host or host:port", entry)
			}
		}
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, fmt.Errorf("%q has an invalid port", entry)
		}
		host = normalizeHost(host)
		if host == "" || strings.ContainsAny(host, "/*@ ") {
			return nil, fmt.Errorf("%q is not host or host:port", entry)
		}
		hosts = append(hosts, net.JoinHostPort(host, port))
	}
	return hosts, nil
}

// Client returns an HTTP client with the given timeout. Unless the policy allows
// it, the client refuses non-public destinations (SSRF hardening for multi-user or
// internet-facing instances).
func Client(timeout time.Duration, policy Policy) *http.Client {
	if policy.AllowPrivate {
		return &http.Client{Timeout: timeout}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			// Resolve and validate the target before dialing, then dial the
			// checked IP so a DNS rebind cannot slip a private address through.
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
				if err != nil {
					return nil, err
				}
				if len(ips) == 0 {
					return nil, fmt.Errorf("no address found for %s", host)
				}
				trusted := policy.permits(host, port)
				for _, ip := range ips {
					if !trusted && IsBlockedIP(ip.IP) {
						return nil, fmt.Errorf("refusing to connect to non-public address %s", ip.IP)
					}
				}
				// Try every checked address: the first may be IPv6 on a host without it.
				var lastErr error
				for _, ip := range ips {
					conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
					if err == nil {
						return conn, nil
					}
					lastErr = err
				}
				return nil, lastErr
			},
		},
	}
}

// cgnat is the carrier-grade NAT range (RFC 6598), which net.IP.IsPrivate does
// not cover but which addresses internal hosts in many cloud setups.
var cgnat = net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// IsBlockedIP reports whether an address is off-limits for user-configured
// destinations.
func IsBlockedIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() ||
		cgnat.Contains(ip)
}

// RedactURL reduces a user-configured URL to what is safe to log or forward:
// the query string is dropped and any userinfo password is masked.
//
// Both halves carry secrets in practice. A "secret address" calendar link
// (iCloud, Google, Nextcloud share) is a bearer token in the query, and a URL
// pasted as https://user:pass@host/cal.ics carries the password in the
// userinfo. Neither belongs in a log file or in a notification delivered to a
// third-party server. What remains — scheme, host, path — is enough to tell two
// sources apart while debugging.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "[redacted]"
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.Redacted()
}

// RedactError removes the raw URL from an error message. Go's transport errors
// embed the request URL verbatim (`Get "https://user:pass@host/x": …`), so
// redacting only the URL an error is logged next to would not help.
func RedactError(err error, raw string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if raw == "" || !strings.Contains(msg, raw) {
		// Unwrap the URL error so its own formatting (which re-adds the URL)
		// is not reused.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			return uerr.Err
		}
		return err
	}
	return errors.New(strings.ReplaceAll(msg, raw, RedactURL(raw)))
}
