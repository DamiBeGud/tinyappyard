package workers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const maxHTTPBody = 256 << 10

type httpsInput struct {
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type httpsOutput struct {
	Status      int    `json:"status"`
	ContentType string `json:"contentType"`
	Body        string `json:"body"`
}

type networkPolicy struct {
	managementHost string
	appDomain      string
}

func (p networkPolicy) validate(target *url.URL) error {
	host := strings.ToLower(strings.TrimSuffix(target.Hostname(), "."))
	if target.Scheme != "https" || host == "" || target.User != nil ||
		(target.Port() != "" && target.Port() != "443") ||
		host == p.managementHost || host == p.appDomain || strings.HasSuffix(host, "."+p.appDomain) ||
		host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return errors.New("worker HTTP requires a public HTTPS destination")
	}
	if ip, err := netip.ParseAddr(host); err == nil && !publicIP(ip) {
		return errors.New("worker HTTP requires a public HTTPS destination")
	}
	return nil
}

// Some special-purpose ranges are reported by Go as global unicast even
// though using them would permit access to shared, transition or local services.
var specialNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}

func publicIP(address netip.Addr) bool {
	addr := address.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.Zone() != "" {
		return false
	}
	for _, reserved := range specialNetworks {
		if reserved.Contains(addr) {
			return false
		}
	}
	return true
}

func dialPublic(ctx context.Context, network, destination string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(destination)
	if err != nil || port != "443" {
		return nil, errors.New("invalid worker HTTPS address")
	}
	resolver := &net.Resolver{PreferGo: true}
	addresses, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addresses) == 0 {
		return nil, errors.New("worker HTTPS lookup failed")
	}
	for _, addr := range addresses {
		if !publicIP(addr) {
			return nil, errors.New("worker HTTPS hostname resolves to a restricted network")
		}
	}

	dialer := &net.Dialer{Timeout: 2 * time.Second}
	for _, addr := range addresses {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("worker HTTPS connection failed")
}

func newHTTPClient(policy networkPolicy, transport http.RoundTripper) *http.Client {
	if transport == nil {
		transport = &http.Transport{
			DialContext:            dialPublic,
			TLSHandshakeTimeout:    2 * time.Second,
			ResponseHeaderTimeout:  2 * time.Second,
			MaxResponseHeaderBytes: 32 << 10,
			DisableKeepAlives:      true,
		}
	}
	return &http.Client{Transport: transport, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) > 3 {
			return errors.New("worker HTTP redirect limit reached")
		}
		if err := policy.validate(request.URL); err != nil {
			return err
		}
		// Avoid forwarding authorization or custom secret-bearing headers.
		if request.URL.Host != via[len(via)-1].URL.Host {
			if request.Method != http.MethodGet && request.Method != http.MethodHead || request.Body != nil {
				return errors.New("worker HTTP redirect would resend a request body to another origin")
			}
			request.Header = make(http.Header)
		}
		return nil
	}}
}

func (s *Service) fetch(ctx context.Context, raw json.RawMessage) (httpsOutput, error) {
	var input httpsInput
	if err := json.Unmarshal(raw, &input); err != nil || len(input.URL) > 2048 || len(input.Headers) > 24 {
		return httpsOutput{}, errors.New("invalid worker HTTPS request")
	}
	if input.Method == "" {
		input.Method = http.MethodGet
	}
	switch input.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return httpsOutput{}, errors.New("invalid worker HTTPS method")
	}
	request, err := http.NewRequestWithContext(ctx, input.Method, input.URL, bytes.NewBufferString(input.Body))
	if err != nil {
		return httpsOutput{}, errors.New("invalid worker HTTPS request")
	}
	if err := s.policy.validate(request.URL); err != nil {
		return httpsOutput{}, err
	}
	for name, value := range input.Headers {
		switch http.CanonicalHeaderKey(name) {
		case "Host", "Connection", "Content-Length", "Transfer-Encoding", "Proxy-Authorization",
			"Proxy-Connection", "Upgrade", "Trailer", "Te":
			return httpsOutput{}, errors.New("restricted worker HTTPS header")
		}
		request.Header.Set(name, value)
	}
	response, err := s.http.Do(request)
	if err != nil {
		return httpsOutput{}, errors.New("worker HTTPS request failed")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxHTTPBody+1))
	if err != nil || len(body) > maxHTTPBody || !utf8.Valid(body) {
		return httpsOutput{}, errors.New("worker HTTPS response exceeded the size limit or was not UTF-8")
	}
	return httpsOutput{Status: response.StatusCode, ContentType: response.Header.Get("Content-Type"), Body: string(body)}, nil
}
