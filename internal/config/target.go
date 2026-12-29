package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Target is a profile and what decides where its requests go and what reads
// them. It is kept with a task, so that a later change of the profile in the
// config can be noticed. Settings that only tune the model are not part of it.
type Target struct {
	Profile string `json:"name"`
	API     string `json:"api"`
	BaseURL string `json:"base_url"` // without a password, if it had one
	Model   string `json:"model"`
	// Extra is Model.ExtraBody, which can name another provider.
	Extra json.RawMessage `json:"extra_body,omitempty"`
}

// Target describes the profile in use, or is nil if the config has none.
func (c *Config) Target() *Target {
	if c.Profile == "" {
		return nil
	}
	t := &Target{Profile: c.Profile, API: c.Model.API, BaseURL: c.Model.Server(), Model: c.Model.Name}
	if len(c.Model.ExtraBody) > 0 {
		t.Extra, _ = json.Marshal(c.Model.ExtraBody)
	}
	return t
}

// Describe says in a few words what a target is.
func (t *Target) Describe() string {
	return fmt.Sprintf("%s (%s at %s)", t.Profile, t.Model, t.BaseURL)
}

// Changes says what is different from an earlier target, one line for each
// thing. The names of the profiles are not compared.
func (t *Target) Changes(was Target) []string {
	var out []string
	add := func(what, before, after string) {
		if before != after {
			if after == "" {
				after = "nothing"
			}
			if before == "" {
				before = "nothing"
			}
			out = append(out, fmt.Sprintf("%s: was %s, now %s", what, before, after))
		}
	}
	if !sameAddress(was.BaseURL, t.BaseURL) {
		add("server", was.BaseURL, t.BaseURL)
	}
	add("api", was.API, t.API)
	add("model", was.Model, t.Model)
	add("extra_body", canonical(was.Extra), canonical(t.Extra))
	return out
}

// sameAddress compares whole addresses, as what follows the host can lead to
// another service. Only the /v1 that igor treats as optional is left out.
func sameAddress(a, b string) bool {
	trim := func(s string) string { return strings.TrimSuffix(strings.TrimRight(s, "/"), "/v1") }
	return trim(a) == trim(b)
}

// canonical writes JSON the one way, since a file it was kept in may have been
// laid out differently.
func canonical(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return string(raw)
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// ServerKey identifies the server at an address by scheme, host and port.
func ServerKey(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return address
	}
	scheme, port := strings.ToLower(u.Scheme), u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	return scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

// MayMove reports whether work may go from one server to another without asking
// the user: it is the same server, or one that the config approves.
func (c *Config) MayMove(from, to string) bool {
	key := ServerKey(to)
	return key == ServerKey(from) || slices.ContainsFunc(c.ApprovedServers, func(s string) bool { return ServerKey(s) == key })
}

func (c *Config) checkServers() error {
	for _, s := range c.ApprovedServers {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf(`approved_servers contains %q, which is not the address of a server, such as "http://localhost:11434"`, s)
		}
		if u.User != nil {
			return errors.New("approved_servers must hold addresses without a user name or password")
		}
	}
	return nil
}
