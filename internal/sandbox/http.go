package sandbox

import (
	"context"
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
)

// cgnat is the carrier-grade NAT range, which netip does not class as private.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// isPublic reports whether addr is an ordinary internet address, as opposed
// to loopback, private-network, link-local (which includes cloud metadata
// endpoints) or other special ranges.
func isPublic(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsValid() &&
		!addr.IsLoopback() &&
		!addr.IsPrivate() &&
		!addr.IsLinkLocalUnicast() &&
		!addr.IsLinkLocalMulticast() &&
		!addr.IsMulticast() &&
		!addr.IsUnspecified() &&
		!cgnat.Contains(addr)
}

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

func newHTTPClient(cfg config.HTTP) *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		// Control runs after DNS resolution, on the address about to be
		// connected to. Checking here rather than on the URL means a host
		// name that resolves to a private address is still refused.
		Control: func(network, address string, _ syscall.RawConn) error {
			if cfg.AllowPrivate {
				return nil
			}
			addrPort, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("refusing to connect to %q", address)
			}
			if !isPublic(addrPort.Addr()) {
				return fmt.Errorf("refusing to connect to non-public address %s", addrPort.Addr())
			}
			return nil
		},
	}

	return &http.Client{
		Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second,
		Transport: &http.Transport{
			Proxy:                 nil, // a proxy would hide the real destination from the dial check
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: time.Duration(cfg.TimeoutSeconds) * time.Second,
			MaxIdleConns:          4,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			return checkURL(cfg, req.URL)
		},
	}
}

type httpResult struct {
	status  int
	body    string
	headers map[string]any
}

func (s *Sandbox) do(ctx context.Context, method, rawURL, body string, headers map[string]any) (*httpResult, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %v", err)
	}
	if err := checkURL(s.httpCfg, u); err != nil {
		return nil, err
	}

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
		res, err := s.do(ctx(), "GET", target, "", nil)
		if err != nil {
			return nil, err
		}
		if res.status < 200 || res.status > 299 {
			return nil, fmt.Errorf("GET returned status %d", res.status)
		}
		return res.body, nil
	})

	// http_request(method, url [, body [, headers]]) ->
	//   {"status": 200, "body": "...", "headers": {...}}
	// Never fails on the status code; the script inspects it.
	r.RegisterFunc("http_request", func(args ...any) (any, error) {
		if err := wantArgs("http_request", args, 2, 4); err != nil {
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
		if len(args) == 4 && args[3] != nil {
			var ok bool
			if headers, ok = args[3].(map[string]any); !ok {
				return nil, fmt.Errorf("http_request expects headers as a map, got %T", args[3])
			}
		}
		res, err := s.do(ctx(), method, target, body, headers)
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": res.status, "body": res.body, "headers": res.headers}, nil
	})
}
