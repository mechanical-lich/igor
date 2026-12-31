package sandbox

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/secrets"
)

func hostAllowed(cfg config.HTTP, host string) bool {
	if len(cfg.AllowHosts) == 0 {
		return true
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, allowed := range cfg.AllowHosts {
		if host == strings.ToLower(allowed) {
			return true
		}
	}
	return false
}

func checkURL(cfg config.HTTP, u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("only http and https URLs are allowed, got %q", u.Scheme)
	}
	if u.User != nil {
		return errors.New("URLs with embedded credentials are not allowed")
	}
	if !hostAllowed(cfg, u.Hostname()) {
		return fmt.Errorf("host %q is not in the allowed hosts list", u.Hostname())
	}
	return nil
}

// newTransport connects only to addresses that allowed has no objection to.
func newTransport(cfg config.HTTP, allowed func(netip.Addr) error) *http.Transport {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		// Control runs after DNS resolution, on the address about to be
		// connected to. Checking here rather than on the URL means a host
		// name that resolves to a private address is still refused.
		Control: func(network, address string, _ syscall.RawConn) error {
			addrPort, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("refusing to connect to %q", address)
			}
			return allowed(addrPort.Addr())
		},
	}
	return &http.Transport{
		Proxy:                 nil, // a proxy would hide the real destination from the dial check
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: time.Duration(cfg.TimeoutSeconds) * time.Second,
		MaxIdleConns:          4,
	}
}

// transports sends a secret over plain http only to private addresses. It has
// connections of its own for that, as one that is open already is not checked.
type transports struct{ usual, private http.RoundTripper }

func (t *transports) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" && !carriedBy(req).None() {
		return t.private.RoundTrip(req)
	}
	return t.usual.RoundTrip(req)
}

type carriedKey struct{}

// carriedBy returns the secrets in the request that the script made. A redirect
// belongs to the same one.
func carriedBy(req *http.Request) secrets.Found {
	found, _ := req.Context().Value(carriedKey{}).(secrets.Found)
	return found
}

func newHTTPClient(cfg config.HTTP, kept *secrets.Store) *http.Client {
	usual := newTransport(cfg, publicOnly(cfg))
	private := newTransport(cfg, func(addr netip.Addr) error {
		if !cfg.AllowPrivate || !secrets.IsPrivate(addr) {
			return fmt.Errorf("refusing to send a secret over plain http to %s; use an https address", addr)
		}
		return nil
	})
	return &http.Client{
		Timeout:   time.Duration(cfg.TimeoutSeconds) * time.Second,
		Transport: &transports{usual, private},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			if err := checkURL(cfg, req.URL); err != nil {
				return err
			}
			// Go takes some headers off when the host changes, but not all, and
			// a redirect may repeat the body. So where the script could not have
			// sent the secret itself, it is not followed.
			for _, found := range []secrets.Found{carriedBy(req), kept.Find(spellings(req.URL.String())...)} {
				if err := checkCarried(cfg, req.URL, found); err != nil {
					return fmt.Errorf("the server redirected to another address: %w", err)
				}
			}
			return nil
		},
	}
}

// FetchClient is for what igor itself fetches from an address that the user gave,
// such as a plugin to install. It accepts only https, also after a redirect, and has
// the same check of the address that it connects to as a plugin's requests. It sends
// nothing about the user: no secret comes near it, and it keeps no cookies. The list
// of allowed hosts is for plugins and does not count here. roots are the authorities to
// trust, or nil for those of the system.
func FetchClient(cfg config.HTTP, roots *x509.CertPool) *http.Client {
	transport := newTransport(cfg, publicOnly(cfg))
	transport.DisableCompression = true // or it adds a header, and sizes are not what they seem
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	return &http.Client{
		Timeout:   time.Duration(cfg.TimeoutSeconds) * time.Second,
		Transport: httpsOnly{transport},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			if req.URL.User != nil {
				return errors.New("the server redirected to an address with a user name or password in it")
			}
			req.Header.Del("Referer")
			return nil
		},
	}
}

type httpsOnly struct{ next http.RoundTripper }

func (h httpsOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return nil, fmt.Errorf("only https is accepted, not %s://%s", req.URL.Scheme, req.URL.Host)
	}
	return h.next.RoundTrip(req)
}

// publicOnly refuses private addresses unless the config allows them.
func publicOnly(cfg config.HTTP) func(netip.Addr) error {
	return func(addr netip.Addr) error {
		if !cfg.AllowPrivate && secrets.IsPrivate(addr) {
			return fmt.Errorf("refusing to connect to non-public address %s", addr)
		}
		return nil
	}
}

// spellings returns an address as it is and with what is URL-encoded in it
// decoded.
func spellings(address string) []string {
	out := []string{address}
	if plain, err := url.PathUnescape(address); err == nil {
		out = append(out, plain)
	}
	if plain, err := url.QueryUnescape(address); err == nil {
		out = append(out, plain)
	}
	return out
}

// checkCarried refuses to send secrets where they may not go, or where they
// could be read on the way.
func checkCarried(cfg config.HTTP, u *url.URL, found secrets.Found) error {
	if found.None() {
		return nil
	}
	if err := found.CheckHost(u); err != nil {
		return err
	}
	if u.Scheme != "https" && !cfg.AllowPrivate {
		return fmt.Errorf("refused, because the request contains the secret %s and the address is not https", found.Names())
	}
	return nil
}

type httpResult struct {
	status  int
	body    string
	headers map[string]any
}

// do makes a request. inAddress names a secret for igor to add to the address, or
// one that is the whole address if rawURL is empty. Without either it is empty.
func (s *Sandbox) do(ctx context.Context, method, rawURL, body string, headers map[string]any, inAddress string) (*httpResult, error) {
	if inAddress == "" {
		return s.send(ctx, method, rawURL, body, headers, "")
	}
	about, err := s.maySecret(ctx, inAddress)
	if err != nil {
		return nil, err
	}
	switch {
	case !about.Address && rawURL == "":
		return nil, fmt.Errorf("the request needs an address, as the secret %s is not a whole one: it has no \"address\": true in secrets.json", inAddress)
	case !about.Address:
		return s.send(ctx, method, rawURL, body, headers, inAddress)
	case rawURL != "":
		return nil, fmt.Errorf("the secret %s is a whole address, so leave the address empty: %s", inAddress, addressUse(inAddress))
	}
	address, err := s.secrets.Value(inAddress)
	if err != nil {
		return nil, err
	}
	res, err := s.send(ctx, method, address, body, headers, "")
	// The script never holds this value, so nor may it find it in an error or in
	// what the service answers.
	if err != nil {
		return nil, errors.New(s.secrets.Blank(err.Error()))
	}
	res.body = s.secrets.Blank(res.body)
	res.headers = s.secrets.BlankAll(res.headers).(map[string]any)
	return res, nil
}

func (s *Sandbox) send(ctx context.Context, method, rawURL, body string, headers map[string]any, inAddress string) (*httpResult, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %v", err)
	}
	if err := checkURL(s.httpCfg, u); err != nil {
		return nil, err
	}
	if inAddress != "" {
		if err := s.addToAddress(ctx, u, inAddress); err != nil {
			return nil, err
		}
	}
	sent := append(spellings(rawURL), spellings(u.String())...)
	sent = append(sent, method, body)
	for name, value := range headers {
		sent = append(sent, name, fmt.Sprint(value))
	}
	found := s.secrets.Find(sent...)
	if err := checkCarried(s.httpCfg, u, found); err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, carriedKey{}, found)

	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(method), u.String(), reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "igor")
	for name, value := range headers {
		req.Header.Set(name, fmt.Sprint(value))
	}

	resp, err := s.client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err // drop the URL the script already knows
		}
		return nil, fmt.Errorf("%s request failed: %v", method, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, s.httpCfg.MaxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading response: %v", err)
	}
	if int64(len(data)) > s.httpCfg.MaxBodyBytes {
		return nil, fmt.Errorf("response is over the %d byte limit", s.httpCfg.MaxBodyBytes)
	}

	result := &httpResult{status: resp.StatusCode, body: string(data), headers: map[string]any{}}
	for name, values := range resp.Header {
		result.headers[strings.ToLower(name)] = strings.Join(values, ", ")
	}
	return result, nil
}

func (s *Sandbox) registerHTTP(r Registrar, ctx func() context.Context) {
	// http_get(url) -> response body. Fails unless the status is 2xx.
	r.RegisterFunc("http_get", func(args ...any) (any, error) {
		if err := wantArgs("http_get", args, 1, 1); err != nil {
			return nil, err
		}
		target, err := wantString("http_get", args[0])
		if err != nil {
			return nil, err
		}
		res, err := s.do(ctx(), "GET", target, "", nil, "")
		if err != nil {
			return nil, err
		}
		if res.status < 200 || res.status > 299 {
			return nil, fmt.Errorf("GET returned status %d", res.status)
		}
		return res.body, nil
	})

	// http_request(method, url [, body [, headers [, secret]]]) ->
	//   {"status": 200, "body": "...", "headers": {...}}
	// Never fails on the status code; the script inspects it.
	r.RegisterFunc("http_request", func(args ...any) (any, error) {
		if err := wantArgs("http_request", args, 2, 5); err != nil {
			return nil, err
		}
		method, err := wantString("http_request", args[0])
		if err != nil {
			return nil, err
		}
		target, err := wantString("http_request", args[1])
		if err != nil {
			return nil, err
		}
		body := ""
		if len(args) >= 3 && args[2] != nil {
			if body, err = wantString("http_request", args[2]); err != nil {
				return nil, err
			}
		}
		var headers map[string]any
		if len(args) >= 4 && args[3] != nil {
			var ok bool
			if headers, ok = args[3].(map[string]any); !ok {
				return nil, fmt.Errorf("http_request expects headers as a map, got %T", args[3])
			}
		}
		inAddress := ""
		if len(args) == 5 && args[4] != nil {
			if inAddress, err = wantString("http_request", args[4]); err != nil {
				return nil, err
			}
			if inAddress == "" {
				return nil, errors.New("http_request takes the name of a secret as its fifth argument, and was given an empty text")
			}
		}
		res, err := s.do(ctx(), method, target, body, headers, inAddress)
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": res.status, "body": res.body, "headers": res.headers}, nil
	})
}
