package sandbox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/secrets"
)

// funcs collects registered functions so tests can call them by name.
type funcs map[string]func(args ...any) (any, error)

func (f funcs) RegisterFunc(name string, fn func(args ...any) (any, error)) { f[name] = fn }

func newSandbox(t *testing.T, edit func(*config.Config)) (funcs, string) {
	t.Helper()
	parent := t.TempDir()
	cfg := config.Default()
	cfg.Workspace = filepath.Join(parent, "workspace")
	if edit != nil {
		edit(&cfg)
	}
	sb, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	f := funcs{}
	sb.Register(f, context.Background)
	return f, parent
}

func TestFileRoundTrip(t *testing.T) {
	f, parent := newSandbox(t, nil)

	if _, err := f["file_write"]("notes/a.txt", "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := f["file_append"]("/notes/a.txt", " world"); err != nil {
		t.Fatal(err)
	}
	got, err := f["file_read"]("notes/a.txt")
	if err != nil || got != "hello world" {
		t.Fatalf("got %q, %v", got, err)
	}
	onDisk, _ := os.ReadFile(filepath.Join(parent, "workspace", "notes", "a.txt"))
	if string(onDisk) != "hello world" {
		t.Errorf("file on disk is %q", onDisk)
	}

	list, _ := f["file_list"]()
	if names := list.([]any); len(names) != 1 || names[0] != "notes/" {
		t.Errorf("list = %v", names)
	}
	if ok, _ := f["file_exists"]("notes/a.txt"); ok != true {
		t.Error("file_exists should be true")
	}
	if _, err := f["file_delete"]("notes/a.txt"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := f["file_exists"]("notes/a.txt"); ok != false {
		t.Error("file_exists should be false after delete")
	}
}

func TestFilesCannotEscapeWorkspace(t *testing.T) {
	f, parent := newSandbox(t, nil)

	secret := filepath.Join(parent, "secret.txt")
	if err := os.WriteFile(secret, []byte("top secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A symlink inside the workspace pointing out of it.
	if err := os.Symlink(parent, filepath.Join(parent, "workspace", "way-out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(parent, "workspace", "link.txt")); err != nil {
		t.Fatal(err)
	}

	escapes := []string{
		"../secret.txt",
		"notes/../../secret.txt",
		"..\\secret.txt",
		"way-out/secret.txt",
		"link.txt",
	}
	for _, p := range escapes {
		if got, err := f["file_read"](p); err == nil {
			t.Errorf("file_read(%q) escaped the workspace and returned %q", p, got)
		}
		if _, err := f["file_write"](p, "overwritten"); err == nil {
			t.Errorf("file_write(%q) escaped the workspace", p)
		}
		if _, err := f["file_delete"](p); err == nil && p != "link.txt" {
			t.Errorf("file_delete(%q) escaped the workspace", p)
		}
	}
	// An absolute path means "from the workspace root", so it cannot name
	// the real file: reading finds nothing, and writing lands inside.
	if got, err := f["file_read"](secret); err == nil {
		t.Errorf("file_read of an absolute host path returned %q", got)
	}
	if _, err := f["file_write"](secret, "inside"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(parent, "workspace", secret)); err != nil {
		t.Errorf("an absolute path should be written inside the workspace: %v", err)
	}

	if _, err := f["file_write"]("way-out/new.txt", "x"); err == nil {
		t.Error("write through an escaping symlinked folder succeeded")
	}
	if _, err := f["dir_create"]("../outside"); err == nil {
		t.Error("dir_create escaped the workspace")
	}
	if _, err := f["file_list"](".."); err == nil {
		t.Error("file_list escaped the workspace")
	}

	if data, _ := os.ReadFile(secret); string(data) != "top secret" {
		t.Errorf("file outside the workspace was changed to %q", data)
	}
	if _, err := os.Stat(filepath.Join(parent, "new.txt")); err == nil {
		t.Error("a file was created outside the workspace")
	}
}

func TestErrorsDoNotLeakHostPaths(t *testing.T) {
	f, parent := newSandbox(t, nil)
	_, err := f["file_read"]("missing.txt")
	if err == nil || strings.Contains(err.Error(), parent) {
		t.Errorf("error should not include the host path: %v", err)
	}
}

func TestFileSizeLimit(t *testing.T) {
	f, _ := newSandbox(t, func(c *config.Config) { c.Limits.MaxFileBytes = 10 })
	if _, err := f["file_write"]("big.txt", strings.Repeat("x", 11)); err == nil {
		t.Error("expected an oversized write to be refused")
	}
}

func TestWorkspaceItselfCannotBeDeleted(t *testing.T) {
	f, _ := newSandbox(t, nil)
	for _, p := range []string{".", "/", ""} {
		if _, err := f["file_delete"](p); err == nil {
			t.Errorf("file_delete(%q) should be refused", p)
		}
	}
}

func TestIsPublic(t *testing.T) {
	private := []string{"127.0.0.1", "10.1.2.3", "192.168.1.1", "172.16.0.1", "169.254.169.254",
		"100.64.0.1", "0.0.0.0", "::1", "fe80::1", "fc00::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1"}
	for _, a := range private {
		if !secrets.IsPrivate(netip.MustParseAddr(a)) {
			t.Errorf("%s should not count as public", a)
		}
	}
	for _, a := range []string{"1.1.1.1", "93.184.216.34", "2606:4700:4700::1111"} {
		if secrets.IsPrivate(netip.MustParseAddr(a)) {
			t.Errorf("%s should count as public", a)
		}
	}
}

func TestHTTPBlocksLocalAddressesByDefault(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer srv.Close()

	f, _ := newSandbox(t, nil)
	if _, err := f["http_get"](srv.URL); err == nil {
		t.Error("expected a request to a loopback address to be refused")
	}
	if hit {
		t.Error("the local server was reached despite the block")
	}
}

func TestHTTPWhenPrivateAllowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing":
			http.Error(w, "nope", http.StatusNotFound)
		case "/big":
			w.Write([]byte(strings.Repeat("x", 200)))
		default:
			w.Header().Set("X-Echo", r.Method+" "+r.Header.Get("X-Token"))
			w.Write([]byte("hello"))
		}
	}))
	defer srv.Close()

	f, _ := newSandbox(t, func(c *config.Config) {
		c.HTTP.AllowPrivate = true
		c.HTTP.MaxBodyBytes = 100
	})

	if body, err := f["http_get"](srv.URL); err != nil || body != "hello" {
		t.Errorf("got %v, %v", body, err)
	}
	if _, err := f["http_get"](srv.URL + "/missing"); err == nil {
		t.Error("http_get should fail on a 404")
	}
	if _, err := f["http_get"](srv.URL + "/big"); err == nil {
		t.Error("expected an oversized response to be refused")
	}

	res, err := f["http_request"]("post", srv.URL, "body", map[string]any{"X-Token": "abc"})
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["status"] != 200 || m["headers"].(map[string]any)["x-echo"] != "POST abc" {
		t.Errorf("unexpected response %v", m)
	}
	res, err = f["http_request"]("GET", srv.URL+"/missing")
	if err != nil || res.(map[string]any)["status"] != 404 {
		t.Errorf("http_request should report a 404 as data: %v, %v", res, err)
	}
}

func TestHTTPHostAllowlistAndSchemes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Redirect to a host that is not on the allowlist.
		http.Redirect(w, r, "http://localhost:1/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	f, _ := newSandbox(t, func(c *config.Config) {
		c.HTTP.AllowPrivate = true
		c.HTTP.AllowHosts = []string{u.Hostname()}
	})

	if _, err := f["http_get"]("http://example.org/"); err == nil || !strings.Contains(err.Error(), "allowed hosts") {
		t.Errorf("expected an allowlist refusal, got %v", err)
	}
	if _, err := f["http_get"](srv.URL); err == nil || !strings.Contains(err.Error(), "allowed hosts") {
		t.Errorf("expected the redirect to be refused by the allowlist, got %v", err)
	}
	for _, bad := range []string{"file:///etc/passwd", "ftp://example.org/x", "http://user:pw@" + u.Host + "/"} {
		if _, err := f["http_get"](bad); err == nil {
			t.Errorf("expected %q to be refused", bad)
		}
	}
}
