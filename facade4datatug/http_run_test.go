package facade4datatug

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/datatug/datatug-core/pkg/datatug"
)

// allowLoopback lets an httptest server on 127.0.0.1 through; every other
// address keeps the production block list.
func allowLoopback(a netip.Addr) bool {
	return a.IsLoopback() || blockedAddrReason(a) == ""
}

func testRunner(p HTTPRunPolicy) *HTTPRunner {
	if p.AllowAddr == nil {
		p.AllowAddr = allowLoopback
	}
	return NewHTTPRunner(p)
}

func run(t *testing.T, r *HTTPRunner, req HTTPRunRequest) (*HTTPRunResponse, error) {
	t.Helper()
	return r.Run(context.Background(), req)
}

func TestBlockedAddrReason(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "fe80::1", "224.0.0.1", "ff02::1",
		"ff01::1", "239.1.1.1", "ff0e::1", "0.0.0.0", "::", "100.64.0.1", "100.127.255.255", "0.1.2.3", "192.0.0.8", "198.18.0.1", "240.0.0.1",
		"64:ff9b::a00:1", "fc00::1", "fd12::1", "fec0::1", "2002:7f00:1::", "::7f00:1", "::127.0.0.1", "2001::1", "64:ff9b:1::7f00:1", "192.0.2.1", "198.51.100.1", "203.0.113.1", "192.88.99.1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
	}
	for _, s := range blocked {
		if blockedAddrReason(netip.MustParseAddr(s)) == "" {
			t.Errorf("%s must be blocked", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "100.63.255.255", "::ffff:8.8.8.8"} {
		if r := blockedAddrReason(netip.MustParseAddr(s)); r != "" {
			t.Errorf("%s must be allowed, got %q", s, r)
		}
	}
	if blockedAddrReason(netip.Addr{}) == "" {
		t.Error("invalid address must be blocked")
	}
}

func TestHTTPRunner_CheckURL(t *testing.T) {
	r := NewHTTPRunner(HTTPRunPolicy{})
	for _, raw := range []string{
		"ftp://example.com/", "file:///etc/passwd", "http://user:pw@example.com/", "http:///path", "http://localhost/",
		"http://app.localhost/", "http://metadata.google.internal/computeMetadata/v1/", "http://metadata.google.internal./",
		"http://169.254.169.254/latest/meta-data/", "http://127.0.0.1:8080/", "http://[::1]/", "http://10.0.0.1/",
		"http://[::ffff:10.0.0.1]/", "http://foo.internal/", "http://instance-data/", "http://100.64.0.1/", "http://0.0.0.0/",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		var blocked *blockedTargetError
		if err := r.checkURL(u); !errors.As(err, &blocked) {
			t.Errorf("%s must be blocked, got %v", raw, err)
		}
	}
	for _, raw := range []string{"https://api.example.com/x?y=1", "http://8.8.8.8/"} {
		u, _ := url.Parse(raw)
		if err := r.checkURL(u); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestHTTPRunner_RejectsInvalidRequests(t *testing.T) {
	r := NewHTTPRunner(HTTPRunPolicy{})
	many := make([]datatug.HTTPHeaderItem, httpRunMaxHeaders+1)
	for i := range many {
		many[i] = datatug.HTTPHeaderItem{Name: "X-A", Value: "1"}
	}
	cases := map[string]HTTPRunRequest{
		"method":          {Method: "TRACE", URL: "https://example.com/"},
		"lower method":    {Method: "get", URL: "https://example.com/"},
		"body too big":    {Method: "POST", URL: "https://example.com/", Body: strings.Repeat("a", HTTPRunMaxRequestBodyBytes+1)},
		"body on GET":     {URL: "https://example.com/", Body: "x"},
		"too many hdrs":   {URL: "https://example.com/", Headers: many},
		"bad url":         {URL: "http://[::1"},
		"scheme":          {URL: "ftp://example.com/"},
		"userinfo":        {URL: "https://u:p@example.com/"},
		"private":         {URL: "http://10.0.0.1/"},
		"metadata":        {URL: "http://169.254.169.254/"},
		"bad header name": {URL: "https://example.com/", Headers: []datatug.HTTPHeaderItem{{Name: "a b", Value: "v"}}},
		"empty name":      {URL: "https://example.com/", Headers: []datatug.HTTPHeaderItem{{Value: "v"}}},
		"crlf":            {URL: "https://example.com/", Headers: []datatug.HTTPHeaderItem{{Name: "X-A", Value: "a\r\nb: c"}}},
	}
	for name, req := range cases {
		resp, err := run(t, r, req)
		if resp != nil || !errors.Is(err, ErrHTTPRunInvalid) {
			t.Errorf("%s: want ErrHTTPRunInvalid, got %v %v", name, resp, err)
		}
	}
	var nilCtx context.Context
	if _, err := r.Run(nilCtx, HTTPRunRequest{URL: "https://example.com/"}); !errors.Is(err, ErrHTTPRunInvalid) {
		t.Errorf("nil context: %v", err)
	}
}

func TestHTTPRunner_DefaultPolicyBlocksLoopbackServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("must not be reached") }))
	defer srv.Close()
	_, err := run(t, NewHTTPRunner(HTTPRunPolicy{}), HTTPRunRequest{URL: srv.URL})
	if !errors.Is(err, ErrHTTPRunInvalid) {
		t.Fatalf("got %v", err)
	}
}

func TestHTTPRunner_ForwardsRequestAndReturnsResponse(t *testing.T) {
	var gotMethod, gotAuth, gotBody, gotHost, gotConn, gotCT string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotAuth, gotHost, gotConn, gotCT = r.Method, r.Header.Get("Authorization"), r.Host, r.Header.Get("Keep-Alive"), r.Header.Get("Content-Type")
		b := make([]byte, 100)
		n, _ := r.Body.Read(b)
		gotBody = string(b[:n])
		w.Header().Set("X-B", "2")
		w.Header().Add("X-A", "1")
		w.Header().Add("X-A", "1b")
		w.Header().Set("Keep-Alive", "timeout=5")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(`{"héllo":true}`))
	}))
	defer srv.Close()
	tick := time.Unix(0, 0)
	r := testRunner(HTTPRunPolicy{Now: func() time.Time { tick = tick.Add(87 * time.Millisecond); return tick }})
	resp, err := run(t, r, HTTPRunRequest{Method: "POST", URL: srv.URL + "/p?q=1", Body: `{"q":1}`, Headers: []datatug.HTTPHeaderItem{
		{Name: "Authorization", Value: "Bearer abc"}, {Name: "Content-Type", Value: "application/json"},
		{Name: "Host", Value: "evil.example"}, {Name: "Keep-Alive", Value: "300"}, {Name: "Connection", Value: "close"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" || gotAuth != "Bearer abc" || gotBody != `{"q":1}` || gotCT != "application/json" {
		t.Errorf("request not forwarded: %s %s %s %s", gotMethod, gotAuth, gotBody, gotCT)
	}
	if strings.Contains(gotHost, "evil") || gotConn != "" {
		t.Errorf("hop-by-hop/host headers leaked: host=%q keep-alive=%q", gotHost, gotConn)
	}
	if resp.Status != 418 || resp.StatusText != "I'm a teapot" || resp.Body != `{"héllo":true}` || resp.BodyEncoding != "utf8" ||
		resp.Truncated || resp.SizeBytes != len(`{"héllo":true}`) || resp.DurationMs != 87 {
		t.Errorf("unexpected response %+v", resp)
	}
	var names []string
	for _, h := range resp.Headers {
		names = append(names, h.Name+"="+h.Value)
	}
	if got := strings.Join(names, ","); !strings.Contains(got, "x-a=1,x-a=1b,x-b=2") || strings.Contains(got, "keep-alive") ||
		strings.Contains(got, "content-length") {
		t.Errorf("response headers: %s", got)
	}
}

func TestHTTPRunner_BodyEncodingAndTruncation(t *testing.T) {
	big := strings.Repeat("a", HTTPRunMaxResponseBodyBytes-1) + "é" + "tail" // é straddles the cap
	serve := func(body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
	}
	bin := serve("\xff\xfe\x00bin")
	defer bin.Close()
	resp, err := run(t, testRunner(HTTPRunPolicy{}), HTTPRunRequest{URL: bin.URL})
	if err != nil || resp.BodyEncoding != "base64" || resp.Body != "//4AYmlu" {
		t.Fatalf("binary body: %v %+v", err, resp)
	}
	srv := serve(big)
	defer srv.Close()
	resp, err = run(t, testRunner(HTTPRunPolicy{}), HTTPRunRequest{URL: srv.URL})
	if err != nil || !resp.Truncated || resp.BodyEncoding != "utf8" || resp.SizeBytes != HTTPRunMaxResponseBodyBytes-1 ||
		len(resp.Body) != HTTPRunMaxResponseBodyBytes-1 {
		t.Fatalf("truncated body: %v truncated=%v enc=%s size=%d", err, resp != nil && resp.Truncated, resp.BodyEncoding, resp.SizeBytes)
	}
	exact := serve(strings.Repeat("b", HTTPRunMaxResponseBodyBytes))
	defer exact.Close()
	resp, err = run(t, testRunner(HTTPRunPolicy{}), HTTPRunRequest{URL: exact.URL})
	if err != nil || resp.Truncated || resp.SizeBytes != HTTPRunMaxResponseBodyBytes {
		t.Fatalf("exact-cap body must not be truncated: %v %+v", err, resp.Truncated)
	}
}

func TestTrimPartialRune(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"abc", "abc"}, {"ab\xc3", "ab"}, {"ab\xe2\x82", "ab"}, {"ab\xe2\x82\xac", "ab\xe2\x82\xac"},
		{"ab\xff", "ab\xff"}, {"\x80\x80\x80\x80", "\x80\x80\x80\x80"}, {"", ""},
	} {
		if got := string(trimPartialRune([]byte(tc.in))); got != tc.want {
			t.Errorf("%q: got %q want %q", tc.in, got, tc.want)
		}
	}
}

func TestHTTPRunner_Redirects(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte("final"))
		case "/hop":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/private":
			http.Redirect(w, r, "http://10.0.0.1/secret", http.StatusFound)
		case "/metadata":
			http.Redirect(w, r, "http://169.254.169.254/latest", http.StatusFound)
		case "/ftp":
			http.Redirect(w, r, "ftp://example.com/", http.StatusFound)
		case "/rebind":
			http.Redirect(w, r, "http://rebind.test:"+portOf(srv.URL)+"/ok", http.StatusFound)
		}
	}))
	defer srv.Close()
	r := testRunner(HTTPRunPolicy{LookupIP: func(_ context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.9.9.9")}, nil
	}})
	if resp, err := run(t, r, HTTPRunRequest{URL: srv.URL + "/hop"}); err != nil || resp.Body != "final" {
		t.Fatalf("redirect follow: %v %+v", err, resp)
	}
	for _, p := range []string{"/private", "/metadata", "/ftp", "/rebind"} {
		if _, err := run(t, r, HTTPRunRequest{URL: srv.URL + p}); !errors.Is(err, ErrHTTPRunInvalid) {
			t.Errorf("%s: want blocked, got %v", p, err)
		}
	}
	if _, err := run(t, r, HTTPRunRequest{URL: srv.URL + "/loop"}); !errors.Is(err, ErrHTTPRunUpstream) || !strings.Contains(err.Error(), "redirects") {
		t.Errorf("loop: %v", err)
	}
}

func portOf(raw string) string {
	u, _ := url.Parse(raw)
	return u.Port()
}

func TestHTTPRunner_DNSResolutionIsVettedAtDialTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("hi " + r.Host)) }))
	defer srv.Close()
	port := portOf(srv.URL)
	resolve := func(addrs ...string) func(context.Context, string) ([]netip.Addr, error) {
		return func(context.Context, string) ([]netip.Addr, error) {
			var out []netip.Addr
			for _, a := range addrs {
				out = append(out, netip.MustParseAddr(a))
			}
			return out, nil
		}
	}
	// A name that resolves to an address the test policy allows is reached.
	r := testRunner(HTTPRunPolicy{LookupIP: resolve("127.0.0.1")})
	if resp, err := run(t, r, HTTPRunRequest{URL: "http://ok.test:" + port + "/"}); err != nil || resp.Body != "hi ok.test:"+port {
		t.Fatalf("resolved name: %v %+v", err, resp)
	}
	// IPv4-mapped IPv6 results are unmapped before dialling.
	r = testRunner(HTTPRunPolicy{LookupIP: resolve("::ffff:127.0.0.1")})
	if _, err := run(t, r, HTTPRunRequest{URL: "http://mapped.test:" + port + "/"}); err != nil {
		t.Fatalf("mapped: %v", err)
	}
	// DNS rebinding: public name resolving to a private or mixed set is refused.
	for _, addrs := range [][]string{{"10.0.0.5"}, {"8.8.8.8", "169.254.169.254"}, {"::ffff:10.0.0.5"}} {
		r = NewHTTPRunner(HTTPRunPolicy{LookupIP: resolve(addrs...)})
		if _, err := run(t, r, HTTPRunRequest{URL: "http://rebind.test/"}); !errors.Is(err, ErrHTTPRunInvalid) {
			t.Errorf("%v: want blocked, got %v", addrs, err)
		}
	}
	// Resolver failures and empty answers are upstream (DNS) failures.
	r = testRunner(HTTPRunPolicy{LookupIP: func(context.Context, string) ([]netip.Addr, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "x"}
	}})
	if _, err := run(t, r, HTTPRunRequest{URL: "http://nx.test/"}); !errors.Is(err, ErrHTTPRunUpstream) || !strings.Contains(err.Error(), "resolve") {
		t.Errorf("dns error: %v", err)
	}
	r = testRunner(HTTPRunPolicy{LookupIP: resolve()})
	if _, err := run(t, r, HTTPRunRequest{URL: "http://empty.test/"}); !errors.Is(err, ErrHTTPRunUpstream) {
		t.Errorf("empty answer: %v", err)
	}
}

func TestHTTPRunner_DefaultSystemResolverSeam(t *testing.T) {
	r := NewHTTPRunner(HTTPRunPolicy{})
	addrs, err := r.policy.LookupIP(context.Background(), "127.0.0.1")
	if err != nil || len(addrs) != 1 || addrs[0].Unmap() != netip.MustParseAddr("127.0.0.1") {
		t.Fatalf("%v %v", addrs, err)
	}
}

func TestHTTPRunner_DefaultDialerReachesAllowedServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("real dial")) }))
	defer srv.Close()
	// Dial left nil: the real net.Dialer (with its Control guard) is used.
	r := NewHTTPRunner(HTTPRunPolicy{AllowAddr: allowLoopback})
	if resp, err := run(t, r, HTTPRunRequest{URL: srv.URL}); err != nil || resp.Body != "real dial" {
		t.Fatalf("%v %+v", err, resp)
	}
}

func TestHTTPRunner_DialControl(t *testing.T) {
	r := NewHTTPRunner(HTTPRunPolicy{})
	for _, addr := range []string{"127.0.0.1:80", "10.0.0.1:443", "[::1]:80", "nohostport", "name.example:80"} {
		var blocked *blockedTargetError
		if err := r.dialControl("tcp", addr, nil); !errors.As(err, &blocked) {
			t.Errorf("%s must be blocked, got %v", addr, err)
		}
	}
	if err := r.dialControl("tcp", "8.8.8.8:443", nil); err != nil {
		t.Errorf("public address: %v", err)
	}
	var blocked *blockedTargetError
	if _, err := r.dialContext(context.Background(), "tcp", "nohostport"); !errors.As(err, &blocked) {
		t.Errorf("unparsable dial address: %v", err)
	}
	if got := blocked.Error(); !strings.HasPrefix(got, "blocked target:") {
		t.Errorf("error text %q", got)
	}
}

func TestHTTPRunner_UpstreamFailures(t *testing.T) {
	// Connection refused through an injected dialer.
	r := testRunner(HTTPRunPolicy{Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("boom 10.0.0.1 secret")
	}})
	_, err := run(t, r, HTTPRunRequest{URL: "http://8.8.8.8/"})
	if !errors.Is(err, ErrHTTPRunUpstream) || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "8.8.8.8") {
		t.Errorf("connect failure must be generic: %v", err)
	}
	// Timeout.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(300 * time.Millisecond) }))
	defer slow.Close()
	r = testRunner(HTTPRunPolicy{Timeout: 50 * time.Millisecond})
	if _, err := run(t, r, HTTPRunRequest{URL: slow.URL}); !errors.Is(err, ErrHTTPRunUpstream) || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("timeout: %v", err)
	}
	// Canceled caller.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := testRunner(HTTPRunPolicy{}).Run(ctx, HTTPRunRequest{URL: slow.URL}); !errors.Is(err, ErrHTTPRunUpstream) || !strings.Contains(err.Error(), "canceled") {
		t.Errorf("cancel: %v", err)
	}
	// Connection dropped mid-body.
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("short"))
		conn, _, _ := w.(http.Hijacker).Hijack()
		_ = conn.Close()
	}))
	defer cut.Close()
	if _, err := run(t, testRunner(HTTPRunPolicy{}), HTTPRunRequest{URL: cut.URL}); !errors.Is(err, ErrHTTPRunUpstream) {
		t.Errorf("mid-body drop: %v", err)
	}
}

func TestHTTPRunner_TLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("secure")) }))
	defer srv.Close()
	if _, err := run(t, testRunner(HTTPRunPolicy{}), HTTPRunRequest{URL: srv.URL}); !errors.Is(err, ErrHTTPRunUpstream) || !strings.Contains(err.Error(), "TLS") {
		t.Errorf("untrusted certificate must be a TLS failure: %v", err)
	}
	r := testRunner(HTTPRunPolicy{TLSConfig: &tls.Config{InsecureSkipVerify: true}}) //nolint:gosec // test server certificate
	if resp, err := run(t, r, HTTPRunRequest{URL: srv.URL}); err != nil || resp.Body != "secure" {
		t.Errorf("tls: %v %+v", err, resp)
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestClassifyRunError(t *testing.T) {
	cases := []struct {
		err  error
		want error
		text string
	}{
		{&blockedTargetError{"x"}, ErrHTTPRunInvalid, "blocked"},
		{errTooManyRedirects, ErrHTTPRunUpstream, "redirects"},
		{&net.DNSError{Err: "no such host"}, ErrHTTPRunUpstream, "resolve"},
		{&tls.CertificateVerificationError{}, ErrHTTPRunUpstream, "TLS"},
		{tls.RecordHeaderError{Msg: "bad"}, ErrHTTPRunUpstream, "TLS"},
		{context.DeadlineExceeded, ErrHTTPRunUpstream, "timed out"},
		{fmt.Errorf("wrap: %w", timeoutErr{}), ErrHTTPRunUpstream, "timed out"},
		{context.Canceled, ErrHTTPRunUpstream, "canceled"},
		{errors.New("other"), ErrHTTPRunUpstream, "could not connect"},
	}
	for _, c := range cases {
		got := classifyRunError(c.err)
		if !errors.Is(got, c.want) || !strings.Contains(got.Error(), c.text) {
			t.Errorf("%v: got %v", c.err, got)
		}
	}
}

func TestHTTPRunner_RedirectStripsCredentialsAcrossHosts(t *testing.T) {
	var got http.Header
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = w.Write([]byte("b"))
	}))
	defer b.Close()
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cross":
			http.Redirect(w, r, "http://b.test:"+portOf(b.URL)+"/", http.StatusFound)
		case "/same":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/ok":
			got = r.Header.Clone()
			_, _ = w.Write([]byte("a"))
		}
	}))
	defer a.Close()
	r := testRunner(HTTPRunPolicy{LookupIP: func(_ context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}})
	headers := []datatug.HTTPHeaderItem{{Name: "X-Api-Key", Value: "k"}, {Name: "Authorization", Value: "Bearer t"}, {Name: "X-Amz-Security-Token", Value: "s"}, {Name: "X-Note", Value: "n"}}
	if _, err := run(t, r, HTTPRunRequest{URL: a.URL + "/cross", Headers: headers}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"X-Api-Key", "Authorization", "X-Amz-Security-Token"} {
		if got.Get(n) != "" {
			t.Errorf("%s leaked to another host", n)
		}
	}
	if got.Get("X-Note") != "n" {
		t.Error("non-credential header must survive")
	}
	if _, err := run(t, r, HTTPRunRequest{URL: a.URL + "/same", Headers: headers}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"X-Api-Key", "Authorization", "X-Amz-Security-Token"} {
		if got.Get(n) == "" {
			t.Errorf("%s must be kept on a same-host redirect", n)
		}
	}
}

func TestStripCredentialsOnRedirect_SchemeDowngrade(t *testing.T) {
	mk := func(u string) *http.Request {
		req, _ := http.NewRequest("GET", u, nil)
		return req
	}
	req := mk("http://h.test/x")
	req.Header.Set("X-Api-Key", "k")
	req.Header.Set("Cookie", "c=1")
	stripCredentialsOnRedirect(req, mk("https://h.test/"))
	if req.Header.Get("X-Api-Key") != "" || req.Header.Get("Cookie") != "" {
		t.Error("downgrade must strip credentials")
	}
	req = mk("https://h.test/x")
	req.Header.Set("X-Api-Key", "k")
	stripCredentialsOnRedirect(req, mk("https://H.test/"))
	if req.Header.Get("X-Api-Key") == "" {
		t.Error("same host https must keep credentials")
	}
}
