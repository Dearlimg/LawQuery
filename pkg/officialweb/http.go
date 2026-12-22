package officialweb

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

const (
	timeout     = 7 * time.Second
	maxResponse = 3 << 20
)

func New(key string) *Client {
	// Control checks the concrete address selected by the dialer, without a
	// second DNS lookup. Never let a proxy choose a different destination.
	dialer := &net.Dialer{Timeout: timeout, Control: checkDestination}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: dialer.DialContext, ForceAttemptHTTP2: true,
			IdleConnTimeout: time.Minute, MaxResponseHeaderBytes: 64 << 10,
		},
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &Client{key: strings.TrimSpace(key), http: client}
}

func (c *Client) Configured() bool { return c.key != "" }

// Additional non-public ranges that IsGlobalUnicast and IsPrivate allow.
var excluded = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var publicIPv6 = netip.MustParsePrefix("2000::/3")

func checkDestination(_, address string, _ syscall.RawConn) error {
	addr, err := netip.ParseAddrPort(address)
	if err != nil || addr.Port() != 443 {
		return errors.New("invalid HTTPS destination")
	}
	ip := addr.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return errors.New("non-public address")
	}
	if ip.Is6() && !publicIPv6.Contains(ip) {
		return errors.New("non-public IPv6 address")
	}
	for _, block := range excluded {
		if block.Contains(ip) {
			return errors.New("reserved address")
		}
	}
	return nil
}

func (c *Client) fetch(req *http.Request) ([]byte, string, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("official web HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxResponse {
		return nil, "", errors.New("official web response too large")
	}
	return data, resp.Header.Get("Content-Type"), nil
}
