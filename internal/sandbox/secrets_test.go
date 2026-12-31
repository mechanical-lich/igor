package sandbox

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/pluginlog"
)

const key = "s3cr/t+Value42"

// withSecrets is a sandbox whose functions are called by a plugin that may use
// the secrets token and maps, both allowed to go to these servers.
func withSecrets(t *testing.T, edit func(*config.Config), servers ...*httptest.Server) (funcs, config.Config) {
	t.Helper()
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace = filepath.Join(cfg.Home, "workspace")
	cfg.LogDir = filepath.Join(cfg.Home, "logs")
	cfg.HTTP.AllowPrivate = true
	if edit != nil {
		edit(&cfg)
	}
	hosts := `"example.com", "192.0.2.1"`
	for _, srv := range servers {
		hosts += `, "` + strings.TrimPrefix(srv.URL, "http://") + `"`
	}
	os.WriteFile(cfg.SecretsPath(), []byte(`{
		"token": {"value": "`+key+`", "hosts": [`+hosts+`]},
		"maps": {"value": "maps/key&1", "hosts": [`+hosts+`], "query": "k"},
		"anywhere": {"value": "goes-anywhere", "query": "k"},
		"other": {"value": "not-approved"}}`), 0o600)
	sb, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	f := funcs{}
	ctx := ForPlugin(context.Background(), Caller{Plugin: "tester", Secrets: []string{"token", "maps", "anywhere"}})
	sb.Register(f, func() context.Context { return ctx })
	return f, cfg
}

func refused(t *testing.T, what string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: got %v, want an error with %q", what, err, want)
	}
}

func TestSecretFunction(t *testing.T) {
	f, _ := withSecrets(t, nil)
	if v, err := f["secret"]("token"); v != key || err != nil {
		t.Errorf("%v, %v", v, err)
	}
	_, err := f["secret"]("other")
	refused(t, "a name that was not listed", err, "written out in the code")
	_, err = f["secret"]("nosuch")
	refused(t, "an unknown name", err, "anywhere, maps, other, token")
	_, err = f["secret"]()
	refused(t, "no name", err, "expects 1 argument")

	// Outside a call to run, as while a plugin is loaded.
	outside, _ := newSandbox(t, nil)
	_, err = outside["secret"]("token")
	refused(t, "outside run", err, "while run is running")
	_, err = outside["log_write"]("x")
	refused(t, "logging outside run", err, "while run is running")
}

// local is the test server under a name that is on no secret's list.
func local(srv *httptest.Server) string { return strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) }

func TestRequestsWithSecrets(t *testing.T) {
	var got *http.Request
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++; got = r }))
	defer srv.Close()
	f, _ := withSecrets(t, nil, srv)
	request := f["http_request"]

	if _, err := request("GET", srv.URL, "", map[string]any{"Authorization": "Bearer " + key}); err != nil || got.Header.Get("Authorization") != "Bearer "+key {
		t.Fatalf("to a host on the list: %v", err)
	}
	if _, err := request("GET", local(srv)+"/plain"); err != nil {
		t.Fatalf("without a secret: %v", err)
	}
	hits = 0
	for what, args := range map[string][]any{
		"header":         {"GET", local(srv), "", map[string]any{"X-Key": key}},
		"header name":    {"GET", local(srv), "", map[string]any{key: "x"}},
		"header list":    {"GET", local(srv), "", map[string]any{"X-Key": []any{key}}},
		"basic header":   {"GET", local(srv), "", map[string]any{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("me:"+key))}},
		"body":           {"POST", local(srv), "x=" + key},
		"body in base64": {"POST", local(srv), base64.StdEncoding.EncodeToString([]byte(key))},
		"encoded body":   {"POST", local(srv), "x=" + url.QueryEscape(key)},
		"address":        {"GET", local(srv) + "/?x=" + url.QueryEscape(key)},
		"odd encoding":   {"GET", local(srv) + "/?x=" + strings.Replace(url.QueryEscape(key), "s", "%73", 1)},
		"path":           {"GET", local(srv) + "/" + key},
		"fifth argument": {"GET", local(srv), "", nil, "maps"},
	} {
		_, err := request(args...)
		refused(t, what, err, "may not be sent to localhost")
	}
	_, err := f["http_get"](local(srv) + "/?x=" + url.QueryEscape(key))
	refused(t, "http_get", err, "may not be sent to localhost")
	// Another port is another service.
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer second.Close()
	_, err = request("GET", second.URL, "", map[string]any{"X-Key": key})
	refused(t, "another port", err, "may not be sent to "+strings.TrimPrefix(second.URL, "http://"))
	if hits != 0 {
		t.Errorf("%d of the refused requests were sent", hits)
	}
	if _, err := request("GET", second.URL, "", map[string]any{"X-Key": "goes-anywhere"}); err != nil || hits != 1 {
		t.Errorf("a secret with no hosts may go to any: %v", err)
	}
}

func TestFifthArgument(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.URL.RawQuery }))
	defer srv.Close()
	f, _ := withSecrets(t, nil, srv)
	request := f["http_request"]

	if _, err := request("GET", srv.URL+"/?z=1&a=2", nil, nil, "maps"); err != nil || got != "z=1&a=2&k=maps%2Fkey%261" {
		t.Errorf("sent %q, %v", got, err)
	}
	if _, err := request("GET", srv.URL, "", map[string]any{}, nil); err != nil || got != "" {
		t.Errorf("without one: %q, %v", got, err)
	}
	_, err := request("GET", srv.URL, "", nil, "token")
	refused(t, "a secret for headers", err, "not one that goes in the address")
	_, err = request("GET", srv.URL, "", nil, "anywhere")
	refused(t, "no list of hosts", err, "has no list of hosts")
	_, err = request("GET", srv.URL+"?k=1", "", nil, "maps")
	refused(t, "the parameter twice", err, "already has the parameter k")
	_, err = request("GET", srv.URL, "", nil, "other")
	refused(t, "not listed", err, "written out in the code")
	_, err = request("GET", srv.URL, "", nil, "")
	refused(t, "empty", err, "empty text")
}

func TestRedirectsWithSecrets(t *testing.T) {
	hits := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer target.Close()
	to := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, http.StatusTemporaryRedirect) }))
	defer srv.Close()
	f, _ := withSecrets(t, nil, srv, target)
	carrying := []any{"POST", srv.URL, "", map[string]any{"X-Key": key}}

	to = target.URL
	if _, err := f["http_request"](carrying...); err != nil || hits != 1 {
		t.Errorf("to a host on the list: %v", err)
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer other.Close()
	to = other.URL
	_, err := f["http_request"](carrying...)
	refused(t, "another port", err, "may not be sent to "+strings.TrimPrefix(other.URL, "http://"))
	to = local(target)
	_, err = f["http_request"](carrying...)
	refused(t, "off the list", err, "may not be sent to localhost")
	_, err = f["http_request"]("GET", srv.URL, "", nil, "maps")
	refused(t, "off the list, from the fifth argument", err, "may not be sent to localhost")
	if hits != 1 {
		t.Error("the redirect was followed")
	}
	if _, err := f["http_request"]("GET", srv.URL); err != nil || hits != 2 {
		t.Errorf("without a secret redirects work as before: %v", err)
	}
	to = local(target) + "/?x=" + url.QueryEscape(key)
	_, err = f["http_request"]("GET", srv.URL)
	refused(t, "a secret in the new address", err, "may not be sent to localhost")
}

func TestSecretsNeedHTTPS(t *testing.T) {
	f, _ := withSecrets(t, func(cfg *config.Config) { cfg.HTTP.AllowPrivate = false })
	_, err := f["http_request"]("GET", "http://example.com", "", map[string]any{"X": key})
	refused(t, "plain http", err, "not https")

	// allow_private permits plain http to private addresses only. The address is
	// refused before anything connects to it, so this does not use the network.
	f, _ = withSecrets(t, nil)
	_, err = f["http_request"]("GET", "http://192.0.2.1", "", map[string]any{"X": key})
	refused(t, "plain http to a public address", err, "over plain http to 192.0.2.1")
	_, err = f["http_request"]("GET", "http://192.0.2.2", "", map[string]any{"X": "goes-anywhere"})
	refused(t, "the same with no list of hosts", err, "over plain http to 192.0.2.2")
}

func TestSecretsAreNotWritten(t *testing.T) {
	f, cfg := withSecrets(t, nil)
	f["file_write"]("a.txt", "before")
	for _, name := range []string{"file_write", "file_append"} {
		for _, text := range []string{"x " + key, url.QueryEscape(key), base64.StdEncoding.EncodeToString([]byte(key)), "not-approved"} {
			_, err := f[name]("a.txt", text)
			refused(t, name, err, "Nothing was written")
		}
		_, err := f[name](key+".txt", "x")
		refused(t, "in the name", err, "Nothing was written")
	}
	_, err := f["dir_create"](key)
	refused(t, "dir_create", err, "Nothing was written")
	if data, _ := os.ReadFile(filepath.Join(cfg.Workspace, "a.txt")); string(data) != "before" {
		t.Errorf("the file is now %q", data)
	}
	if entries, _ := os.ReadDir(cfg.Workspace); len(entries) != 1 {
		t.Errorf("something was made: %v", entries)
	}
}

func TestLogWrite(t *testing.T) {
	f, cfg := withSecrets(t, nil)
	if ok, err := f["log_write"]("sent " + key); ok != true || err != nil {
		t.Fatalf("%v, %v", ok, err)
	}
	if text, _ := pluginlog.Read(cfg.PluginLogDir(), "tester"); !strings.HasSuffix(text, "  sent [secret token]\n") {
		t.Errorf("log: %q", text)
	}
	off, _ := withSecrets(t, func(cfg *config.Config) { cfg.LogDir = "" })
	if ok, err := off["log_write"]("x"); ok != false || err != nil {
		t.Errorf("with logging off: %v, %v", ok, err)
	}
}
