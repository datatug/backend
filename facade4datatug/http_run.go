package facade4datatug

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/datatug/datatug-core/pkg/datatug"
)

// Limits of the HTTP run proxy (POST /v0/datatug/http/run).
const (
	HTTPRunMaxRequestBodyBytes  = 256 * 1024
	HTTPRunMaxResponseBodyBytes = 5 * 1024 * 1024
	HTTPRunMaxRedirects         = 5
	HTTPRunTimeout              = 30 * time.Second
	httpRunMaxHeaders           = 50
	httpRunMaxParameters        = 100
)

var (
	// ErrHTTPRunInvalid marks a malformed request or a blocked target (HTTP 400).
	ErrHTTPRunInvalid = errors.New("invalid HTTP run request")
	// ErrHTTPRunUpstream marks an upstream failure: DNS, connect, TLS, timeout (HTTP 502).
	ErrHTTPRunUpstream = errors.New("HTTP run upstream failure")
)

// HTTPRunRequest is one proxied request. Credential headers are allowed here:
// this is a run, not a save. Neither headers nor body are ever logged.
//
// A request that carries Parameters, even an empty list, is in template mode
// (datatug-apps spec http-query-parameters REQ:server-template-endpoint): URL,
// headers and body are {name} templates that the server substitutes itself
// with datatug.SubstituteHTTPRunParameters, so the SSRF guard below always
// evaluates the FINAL URL and a client-substituted URL is never trusted as
// template output. Without Parameters the request is literal, as before:
// braces in its URL are sent as they are.
type HTTPRunRequest struct {
	Method     string                   `json:"method,omitempty"`
	URL        string                   `json:"url"`
	Headers    []datatug.HTTPHeaderItem `json:"headers,omitempty"`
	Body       string                   `json:"body,omitempty"`
	Parameters *[]datatug.Parameter     `json:"parameters,omitempty"`
}

// HTTPRunResponse is the upstream answer, whatever its status.
type HTTPRunResponse struct {
	Status       int                      `json:"status"`
	StatusText   string                   `json:"statusText"`
	Headers      []datatug.HTTPHeaderItem `json:"headers"`
	Body         string                   `json:"body"`
	BodyEncoding string                   `json:"bodyEncoding"`
	Truncated    bool                     `json:"truncated"`
	SizeBytes    int                      `json:"sizeBytes"`
	DurationMs   int64                    `json:"durationMs"`
}

// HTTPRunPolicy holds the seams of the SSRF-guarded runner. The zero value is
// the production policy; tests inject the dialer, resolver, clock and the
// address policy so no test needs the network.
type HTTPRunPolicy struct {
	// LookupIP resolves a host name; nil uses the system resolver.
	LookupIP func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial opens a connection to an already-vetted ip:port; nil uses a
	// net.Dialer whose Control hook re-vets the address as a second guard.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// AllowAddr overrides the default address block list (tests only).
	AllowAddr func(netip.Addr) bool
	// Now is the clock for durationMs; nil uses time.Now.
	Now func() time.Time
	// Timeout overrides HTTPRunTimeout (tests only).
	Timeout time.Duration
	// TLSConfig overrides the client TLS config (tests only).
	TLSConfig *tls.Config
}

// HTTPRunner executes proxied HTTP requests behind the SSRF guard.
type HTTPRunner struct {
	policy HTTPRunPolicy
	client *http.Client
}

// NewHTTPRunner builds a runner; pass HTTPRunPolicy{} for production.
func NewHTTPRunner(policy HTTPRunPolicy) *HTTPRunner {
	r := &HTTPRunner{policy: policy}
	if r.policy.LookupIP == nil {
		r.policy.LookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	if r.policy.AllowAddr == nil {
		r.policy.AllowAddr = func(a netip.Addr) bool { return blockedAddrReason(a) == "" }
	}
	if r.policy.Now == nil {
		r.policy.Now = time.Now
	}
	if r.policy.Timeout <= 0 {
		r.policy.Timeout = HTTPRunTimeout
	}
	if r.policy.Dial == nil {
		d := &net.Dialer{Timeout: 10 * time.Second, Control: r.dialControl}
		r.policy.Dial = d.DialContext
	}
	transport := &http.Transport{
		Proxy:                 nil, // never honour environment proxies
		DialContext:           r.dialContext,
		TLSClientConfig:       r.policy.TLSConfig,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: r.policy.Timeout,
		DisableKeepAlives:     true,
	}
	r.client = &http.Client{
		Transport: transport,
		Timeout:   r.policy.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > HTTPRunMaxRedirects {
				return errTooManyRedirects
			}
			if len(via) > 0 {
				stripCredentialsOnRedirect(req, via[0])
			}
			return r.checkURL(req.URL)
		},
	}
	return r
}

// stripCredentialsOnRedirect removes every credential header from req when the
// redirect leaves the original host or downgrades https to http, so a
// redirecting upstream cannot harvest the caller's secrets.
func stripCredentialsOnRedirect(req, original *http.Request) {
	crossHost := !strings.EqualFold(req.URL.Host, original.URL.Host)
	downgrade := original.URL.Scheme == "https" && req.URL.Scheme != "https"
	if !crossHost && !downgrade {
		return
	}
	for name := range req.Header {
		if datatug.IsCredentialHTTPHeader(name) {
			req.Header.Del(name)
		}
	}
	req.Header.Del("Authorization")
	req.Header.Del("Cookie")
}

var errTooManyRedirects = errors.New("too many redirects")

type blockedTargetError struct{ reason string }

func (e *blockedTargetError) Error() string { return "blocked target: " + e.reason }

func (r *HTTPRunner) dialControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return &blockedTargetError{"unparsable address"}
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return &blockedTargetError{"unparsable address"}
	}
	if !r.policy.AllowAddr(addr) {
		return &blockedTargetError{"address is not publicly routable"}
	}
	return nil
}

// dialContext resolves the host itself, vets EVERY resolved address and dials
// a vetted IP literal, so the address that was checked is the address that is
// connected to (no DNS-rebinding window), for the first request and every redirect.
func (r *HTTPRunner) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, &blockedTargetError{"unparsable address"}
	}
	var addrs []netip.Addr
	if ip, perr := netip.ParseAddr(host); perr == nil {
		addrs = []netip.Addr{ip}
	} else {
		if addrs, err = r.policy.LookupIP(ctx, host); err != nil {
			return nil, err
		}
	}
	if len(addrs) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	for _, a := range addrs {
		if !r.policy.AllowAddr(a.Unmap()) {
			return nil, &blockedTargetError{"address is not publicly routable"}
		}
	}
	return r.policy.Dial(ctx, network, net.JoinHostPort(addrs[0].Unmap().String(), port))
}

// blockedAddrReason returns why a is not a public unicast address ("" if it is).
func blockedAddrReason(a netip.Addr) string {
	a = a.Unmap()
	switch {
	case !a.IsValid():
		return "invalid address"
	case a.IsUnspecified():
		return "unspecified address"
	case a.IsLoopback():
		return "loopback address"
	case a.IsPrivate():
		return "private address"
	case a.IsLinkLocalUnicast(), a.IsLinkLocalMulticast(), a.IsInterfaceLocalMulticast():
		return "link-local address"
	case a.IsMulticast():
		return "multicast address"
	}
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return "reserved address"
		}
	}
	return ""
}

var blockedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8",       // "this" network
		"100.64.0.0/10",   // CGNAT
		"192.0.0.0/24",    // IETF protocol assignments
		"198.18.0.0/15",   // benchmarking
		"240.0.0.0/4",     // reserved
		"64:ff9b::/96",    // NAT64 can embed private IPv4
		"fc00::/7",        // unique-local (also covered by IsPrivate)
		"fec0::/10",       // deprecated site-local
		"2002::/16",       // 6to4 can embed private IPv4
		"2001::/32",       // Teredo
		"64:ff9b:1::/48",  // local-use NAT64
		"::/96",           // deprecated IPv4-compatible
		"192.0.2.0/24",    // TEST-NET-1
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"192.88.99.0/24",  // deprecated 6to4 relay anycast
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

var blockedHostNames = map[string]bool{
	"metadata.google.internal": true,
	"metadata":                 true,
	"instance-data":            true,
	"localhost":                true,
}

// checkURL validates scheme, userinfo and host before any connection is made.
func (r *HTTPRunner) checkURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return &blockedTargetError{"only http and https URLs are allowed"}
	}
	if u.User != nil {
		return &blockedTargetError{"credentials in the URL are not allowed"}
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return &blockedTargetError{"URL has no host"}
	}
	if blockedHostNames[host] || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".internal") {
		return &blockedTargetError{"host is not allowed"}
	}
	if a, err := netip.ParseAddr(host); err == nil && !r.policy.AllowAddr(a.Unmap()) {
		return &blockedTargetError{"address is not publicly routable"}
	}
	return nil
}

// hopByHop are never forwarded in either direction (RFC 7230 6.1), plus the
// headers the transport owns.
var hopByHop = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-authenticate": true, "proxy-authorization": true,
	"proxy-connection": true, "te": true, "trailer": true, "transfer-encoding": true, "upgrade": true,
	"host": true, "content-length": true,
}

// HTTPRunTemplateError is a template-mode failure (HTTP 400) that keeps the
// core error's structure. Its text is fixed: the free-text Detail and the
// caller-chosen parameter and header names never reach it, so use
// Sanitised for anything that goes on the wire.
type HTTPRunTemplateError struct {
	Template *datatug.HTTPTemplateError
}

func (e *HTTPRunTemplateError) Error() string {
	return ErrHTTPRunInvalid.Error() + ": the request template is not valid"
}

// Unwrap lets errors.Is match ErrHTTPRunInvalid and errors.As the core error.
func (e *HTTPRunTemplateError) Unwrap() []error { return []error{ErrHTTPRunInvalid, e.Template} }

var (
	safeParameterID = regexp.MustCompile(`^[a-zA-Z0-9_]{1,64}$`)
	safeHeaderName  = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,64}$")
)

// Sanitised returns the error's wire fields. A parameter id or header name
// that is not plain (the caller chose it) is dropped, never echoed.
func (e *HTTPRunTemplateError) Sanitised() (code, parameter, position, header string) {
	code, position = string(e.Template.Code), string(e.Template.Position)
	if safeParameterID.MatchString(e.Template.Parameter) {
		parameter = e.Template.Parameter
	}
	if safeHeaderName.MatchString(e.Template.Header) {
		header = e.Template.Header
	}
	return
}

func invalidRun(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrHTTPRunInvalid, fmt.Sprintf(format, args...))
}

// Run executes the request. It returns ErrHTTPRunInvalid (400) for a bad
// request or blocked target and ErrHTTPRunUpstream (502) for upstream failures.
func (r *HTTPRunner) Run(ctx context.Context, req HTTPRunRequest) (*HTTPRunResponse, error) {
	if req.Parameters != nil {
		if len(*req.Parameters) > httpRunMaxParameters {
			return nil, invalidRun("at most %d parameters are allowed", httpRunMaxParameters)
		}
		out, err := datatug.SubstituteHTTPRunParameters(datatug.HTTPRequestTemplate{
			Method: req.Method, URL: req.URL, Headers: req.Headers, Body: req.Body,
		}, *req.Parameters)
		if err != nil {
			// The template error names the parameter and position, never a value.
			// Every error here is a core template error; an empty one is the
			// safe zero value for anything else.
			te := &datatug.HTTPTemplateError{}
			_ = errors.As(err, &te)
			return nil, &HTTPRunTemplateError{Template: te}
		}
		req = HTTPRunRequest{Method: out.Method, URL: out.URL, Headers: out.Headers, Body: out.Body}
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
	default:
		return nil, invalidRun("unsupported method")
	}
	if len(req.Body) > HTTPRunMaxRequestBodyBytes {
		return nil, invalidRun("request body is over %d bytes", HTTPRunMaxRequestBodyBytes)
	}
	if req.Body != "" && !datatug.HTTPMethodAllowsBody(method) {
		return nil, invalidRun("a body is only allowed for POST, PUT, PATCH and DELETE")
	}
	if len(req.Headers) > httpRunMaxHeaders {
		return nil, invalidRun("at most %d headers are allowed", httpRunMaxHeaders)
	}
	u, err := url.Parse(req.URL)
	if err != nil {
		return nil, invalidRun("URL is not valid")
	}
	if err = r.checkURL(u); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrHTTPRunInvalid, err.Error())
	}
	var body io.Reader
	if req.Body != "" {
		body = strings.NewReader(req.Body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, invalidRun("request could not be built")
	}
	for i, h := range req.Headers {
		if !datatug.IsHTTPToken(h.Name) {
			return nil, invalidRun("header %d has an invalid name", i)
		}
		if strings.ContainsAny(h.Value, "\r\n") {
			return nil, invalidRun("header %d has a line break in its value", i)
		}
		if hopByHop[strings.ToLower(h.Name)] {
			continue
		}
		httpReq.Header.Add(h.Name, h.Value)
	}
	started := r.policy.Now()
	resp, err := r.client.Do(httpReq)
	if err != nil {
		return nil, classifyRunError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, HTTPRunMaxResponseBodyBytes+1))
	truncated := len(raw) > HTTPRunMaxResponseBodyBytes
	if truncated {
		raw = raw[:HTTPRunMaxResponseBodyBytes]
	} else if err != nil {
		return nil, classifyRunError(err)
	}
	out := &HTTPRunResponse{
		Status:     resp.StatusCode,
		StatusText: http.StatusText(resp.StatusCode),
		Headers:    []datatug.HTTPHeaderItem{},
		Truncated:  truncated,
	}
	for name, values := range resp.Header {
		if hopByHop[strings.ToLower(name)] {
			continue
		}
		for _, v := range values {
			out.Headers = append(out.Headers, datatug.HTTPHeaderItem{Name: strings.ToLower(name), Value: v})
		}
	}
	sortHeaderItems(out.Headers)
	if truncated {
		raw = trimPartialRune(raw)
	}
	out.SizeBytes = len(raw)
	if utf8.Valid(raw) {
		out.Body, out.BodyEncoding = string(raw), "utf8"
	} else {
		out.Body, out.BodyEncoding = base64.StdEncoding.EncodeToString(raw), "base64"
	}
	out.DurationMs = r.policy.Now().Sub(started).Milliseconds()
	return out, nil
}

func sortHeaderItems(items []datatug.HTTPHeaderItem) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j].Name < items[j-1].Name; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

// trimPartialRune drops an incomplete trailing UTF-8 sequence left by truncation.
func trimPartialRune(b []byte) []byte {
	for i := 1; i <= utf8.UTFMax && i <= len(b); i++ {
		if start := len(b) - i; utf8.RuneStart(b[start]) {
			if !utf8.FullRune(b[start:]) {
				return b[:start]
			}
			break
		}
	}
	return b
}

// classifyRunError turns a transport error into a message that never echoes
// the URL, headers or body.
func classifyRunError(err error) error {
	var blocked *blockedTargetError
	if errors.As(err, &blocked) {
		return fmt.Errorf("%w: %s", ErrHTTPRunInvalid, blocked.Error())
	}
	upstream := func(msg string) error { return fmt.Errorf("%w: %s", ErrHTTPRunUpstream, msg) }
	var dns *net.DNSError
	var certErr *tls.CertificateVerificationError
	var recErr tls.RecordHeaderError
	var netErr net.Error
	switch {
	case errors.Is(err, errTooManyRedirects):
		return upstream("too many redirects")
	case errors.As(err, &dns):
		return upstream("could not resolve the host name")
	case errors.As(err, &certErr), errors.As(err, &recErr):
		return upstream("TLS handshake failed")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return upstream("the upstream request timed out")
	case errors.Is(err, context.Canceled):
		return upstream("the request was canceled")
	}
	return upstream("could not connect to the upstream server")
}
