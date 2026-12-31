package sandbox

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
)

const hookPath = "/hooks/12345678901234567890/Abcd-efgh_ijkl-mnop"

func withAddress(t *testing.T, address string, allowPrivate bool) (funcs, *Sandbox) {
	t.Helper()
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace = filepath.Join(cfg.Home, "workspace")
	cfg.HTTP.AllowPrivate = allowPrivate
	os.WriteFile(cfg.SecretsPath(), []byte(`{"hook": {"value": "`+address+`", "address": true}, "token": {"value": "`+key+`"}, "other": {"value": "https://example.com/hooks/other", "address": true}}`), 0o600)
	sb, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	if err := sb.Secrets().Err(); err != nil {
		t.Fatal(err)
	}
	f := funcs{}
	ctx := ForPlugin(context.Background(), Caller{Plugin: "tester", Secrets: []string{"token", "hook"}})
	sb.Register(f, func() context.Context { return ctx })
	return f, sb
}

func TestAddressSecret(t *testing.T) {
	var got *http.Request
	var body string
	answer, to := "", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to != "" && r.URL.Path != "/again" {
			http.Redirect(w, r, to, http.StatusTemporaryRedirect)
			return
		}
		data, _ := io.ReadAll(r.Body)
		got, body = r, string(data)
		w.Header().Set("X-Echo", answer)
		io.WriteString(w, answer)
	}))
	defer srv.Close()
	f, _ := withAddress(t, srv.URL+hookPath+"?thread=1", true)
	post := func(args ...any) (map[string]any, error) {
		v, err := f["http_request"](args...)
		m, _ := v.(map[string]any)
		return m, err
	}
	if _, err := post("POST", "", "hello", map[string]any{"X-A": "b"}, "hook"); err != nil || got.URL.RequestURI() != hookPath+"?thread=1" || body != "hello" || got.Header.Get("X-A") != "b" {
		t.Fatalf("%v, %v", got, err)
	}

	// What the service says back does not give it to the script.
	answer = `{"token": "Abcd-efgh_ijkl-mnop", "url": "` + srv.URL + hookPath + `?thread=1"}`
	res, err := post("GET", "", "", nil, "hook")
	if err != nil || res["body"] != `{"token": "[secret hook]", "url": "[secret hook]"}` || res["headers"].(map[string]any)["x-echo"] != res["body"] {
		t.Errorf("%v, %v", res, err)
	}

	_, err = f["secret"]("hook")
	refused(t, "secret()", err, `http_request("POST", "", body, headers, "hook")`)
	_, err = post("POST", srv.URL, "", nil, "hook")
	refused(t, "with an address too", err, "leave the address empty")
	_, err = post("POST", "", "", nil, "token")
	refused(t, "another kind of secret", err, "needs an address")
	_, err = post("POST", "", "", nil, "other")
	refused(t, "one not named in the code", err, "written out in the code")
	_, err = post("POST", "", "")
	refused(t, "no secret", err, "only http and https")
	_, err = f["file_write"]("a.txt", "x Abcd-efgh_ijkl-mnop")
	refused(t, "writing its token", err, "secret hook")

	got = nil
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r }))
	defer other.Close()
	for _, to = range []string{other.URL, local(srv) + "/again"} {
		if _, err = post("POST", "", "", nil, "hook"); err == nil || got != nil || !strings.Contains(err.Error(), "may not be sent to") || strings.Contains(err.Error(), "Abcd") {
			t.Errorf("redirected to %s: %v", to, err)
		}
	}
	if to = "/again"; true {
		if _, err = post("POST", "", "", nil, "hook"); err != nil || got == nil {
			t.Errorf("on the same host: %v", err)
		}
	}
	// Go quotes an address it is redirected to and cannot read.
	to = "http://[" + hookPath
	if _, err = post("POST", "", "", nil, "hook"); err == nil || strings.Contains(err.Error(), "Abcd") {
		t.Errorf("a bad redirect: %v", err)
	}
	srv.Close()
	if _, err = post("POST", "", "", nil, "hook"); err == nil || strings.Contains(err.Error(), "hooks") {
		t.Errorf("no answer: %v", err)
	}
}

func TestAddressSecretOverPlainHTTP(t *testing.T) {
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace = filepath.Join(cfg.Home, "workspace")
	os.WriteFile(cfg.SecretsPath(), []byte(`{"hook": {"value": "http://10.0.0.1/hooks/x", "address": true}}`), 0o600)
	sb, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	refused(t, "plain http", sb.Secrets().Err(), "http.allow_private")
}
