// Package secrets keeps the keys that the user lets plugins use, and finds them
// in text so that they do not end up where they could be read.
//
// They are in one file in igor's home folder, which only the user writes. No
// value leaves this package except through Value, which is for handing it to a
// plugin that the user has approved, or to a request.
package secrets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/mechanical-lich/igor/internal/paths"
)

// minLength is the shortest value allowed. Something shorter would turn up in
// ordinary text by chance, and be blanked there.
const minLength = 8

// Secret is what may be known about one: everything but its value.
type Secret struct {
	Name, Description string
	// Hosts are where the value may be sent: host names in lower case, with a port
	// if it is not the usual one. One such as *.example.com stands for every host whose
	// name ends in .example.com, and not for example.com itself. With none it may be sent to any host, and the
	// user's approval of the plugin is what guards it.
	Hosts []string
	// Query is the query parameter that igor puts the value in, for a service
	// that takes its key in the address. It is empty for the others.
	Query string
	// NoSend means the value may not be in any request at all. It is for a key
	// that a plugin only works with itself, such as one for decoding a file.
	NoSend bool
	// Address means the value is a whole web address, such as that of a webhook,
	// where whoever knows it may post. igor makes the request to it, and no script
	// is given it. Hosts then holds its one host, unless the value is missing.
	Address bool
}

// Allows reports whether the value may be sent to the host and port of an
// address. A host listed without a port allows only the usual one.
func (s *Secret) Allows(u *url.URL) bool {
	port := u.Port()
	if port == "" {
		port = usualPorts[u.Scheme]
	}
	if s.NoSend {
		return false
	}
	short, full := Place(u), place(u.Hostname(), port)
	return len(s.Hosts) == 0 || slices.ContainsFunc(s.Hosts, func(listed string) bool {
		return listed == short || listed == full || underWildcard(listed, short) || underWildcard(listed, full)
	})
}

var (
	// labelsRE is the names in front of the one in a wildcard. An address with other
	// characters is no host name: an IPv6 address can have any text after a %.
	labelsRE = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)
	// wildcardRE is a wildcard without its port. Two names have to follow the *, as *.com
	// would be nearly everywhere, and the last is none of an IP address.
	wildcardRE = regexp.MustCompile(`^\*(\.[a-z0-9_-]+)+\.[a-z0-9-]*[a-z][a-z0-9-]*$`)
)

// underWildcard reports whether a place is one that a wildcard in a list stands for. Both
// have a port, or neither.
func underWildcard(listed, place string) bool {
	suffix, is := strings.CutPrefix(listed, "*")
	if !is {
		return false
	}
	labels, under := strings.CutSuffix(place, suffix)
	return under && labelsRE.MatchString(labels)
}

// SentTo says in words where the value may go.
func (s *Secret) SentTo() string {
	if s.NoSend {
		return "nowhere: it is never sent in a request"
	}
	if s.Address && len(s.Hosts) == 0 {
		return "the host in its address, which is not known, as it has no value now"
	}
	if len(s.Hosts) == 0 {
		return "any host"
	}
	return strings.Join(s.Hosts, ", ")
}

type entry struct {
	Secret
	value string
	// problem is why the value cannot be used, if it cannot.
	problem error
}

// known is a value that igor has read at some time.
type known struct {
	name, value string
	address     bool
}

// Store reads the secrets file, again whenever it has changed. It is safe to
// use from several goroutines.
type Store struct {
	path, workspace string
	allowPrivate    bool

	mu      sync.Mutex
	read    fs.FileInfo // the file as it was read; nil if there was none
	started bool
	entries map[string]entry
	err     error
	// known also holds values that have since been changed or removed: a plugin
	// may still have one in a variable.
	known    []known
	forms    []form
	replacer *strings.Replacer
}

// Open returns the secrets in a file, which need not exist. If the file cannot
// be used, Err says why and there are no secrets until that is put right.
// allowPrivate is the setting http.allow_private, without which an address that is
// a secret has to be https.
func Open(path, workspace string, allowPrivate bool) *Store {
	s := &Store{path: path, workspace: workspace, allowPrivate: allowPrivate}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	return s
}

// Err is what is wrong with the file. Programs refuse to start with one.
func (s *Store) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	return s.err
}

// Warnings are things the user should know that do not stop igor.
func (s *Store) Warnings() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	var out []string
	if s.read != nil && runtime.GOOS != "windows" && s.read.Mode().Perm()&0o044 != 0 {
		out = append(out, fmt.Sprintf("other users of this computer can read your secrets. To stop that, run: chmod 600 %q", s.path))
	}
	for _, name := range slices.Sorted(maps.Keys(s.entries)) {
		e := s.entries[name]
		if e.problem != nil {
			out = append(out, e.problem.Error())
		}
		if e.Query != "" && len(e.Hosts) == 0 {
			out = append(out, fmt.Sprintf(`igor does not add the secret %q to an address until it has a list of hosts in secrets.json, although it has "query"`, name))
		}
	}
	return out
}

// List describes the secrets there are, sorted by name.
func (s *Store) List() []Secret {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	var out []Secret
	for _, name := range slices.Sorted(maps.Keys(s.entries)) {
		out = append(out, s.entries[name].Secret)
	}
	return out
}

// Get describes one secret, or returns an error that names those there are.
func (s *Store) Get(name string) (Secret, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := s.get(name)
	return e.Secret, err
}

// Value returns the value of a secret.
func (s *Store) Value(name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := s.get(name)
	if err != nil {
		return "", err
	}
	return e.value, e.problem
}

func (s *Store) get(name string) (entry, error) {
	s.refresh()
	if s.err != nil {
		// Not what the mistake is: this goes to the model, and that names folders.
		return entry{}, errors.New("no secret can be used, because there is a mistake in the user's secrets.json. igor says what it is when it is started")
	}
	if e, ok := s.entries[name]; ok {
		return e, nil
	}
	if len(s.entries) == 0 {
		return entry{}, fmt.Errorf("there is no secret named %q, nor any other. Only the user can add one, in the file secrets.json in igor's home folder", name)
	}
	return entry{}, fmt.Errorf("there is no secret named %q. The ones there are: %s", name, strings.Join(slices.Sorted(maps.Keys(s.entries)), ", "))
}

// refresh reads the file if it is not as it was. Call it with the lock held.
func (s *Store) refresh() {
	now, err := os.Stat(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.read, s.entries, s.err, s.started = nil, nil, nil, true
		return
	case err != nil:
		s.read, s.entries, s.started = nil, nil, true
		s.err = fmt.Errorf("the secrets file cannot be read: %w", err)
		return
	}
	if s.started && s.read != nil && os.SameFile(s.read, now) && s.read.Size() == now.Size() &&
		s.read.ModTime().Equal(now.ModTime()) && s.read.Mode() == now.Mode() {
		return
	}
	s.read, s.started = now, true
	s.entries, s.err = load(s.path, s.workspace, s.allowPrivate)
	if s.err != nil {
		s.entries = nil
		return
	}
	for _, name := range slices.Sorted(maps.Keys(s.entries)) {
		if k := (known{name, s.entries[name].value, s.entries[name].Address}); k.value != "" && !slices.Contains(s.known, k) {
			s.known = append(s.known, k)
		}
	}
	s.prepare()
}

var (
	nameRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	queryRE = regexp.MustCompile(`^[A-Za-z0-9_.\-]{1,100}$`)
)

func load(path, workspace string, allowPrivate bool) (map[string]entry, error) {
	if paths.Within(workspace, path) {
		return nil, fmt.Errorf("the secrets file %s is inside the workspace %s, where plugins and the model could read it. Move one of them, or change home or workspace in the config", path, workspace)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the secrets file cannot be read: %w", err)
	}
	type written struct {
		Description string   `json:"description"`
		Value       *string  `json:"value"`
		Env         *string  `json:"env"`
		Hosts       []string `json:"hosts"`
		Query       string   `json:"query"`
		Send        *bool    `json:"send"`
		Address     bool     `json:"address"`
	}
	var all map[string]written
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&all); err != nil {
		// The error can quote a few characters of the file, but only where a
		// value is not even a string.
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("%s: there is something after the end of the list of secrets", path)
	}

	entries := map[string]entry{}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		w := all[name]
		wrong := func(format string, args ...any) error {
			return fmt.Errorf("%s: the secret %q %s", path, name, fmt.Sprintf(format, args...))
		}
		if !nameRE.MatchString(name) {
			return nil, wrong("needs a simpler name: letters, digits and _ only, not starting with a digit, and 64 at most")
		}
		e := entry{Secret: Secret{Name: name, Description: strings.Join(strings.Fields(w.Description), " "), Query: w.Query}}
		switch {
		case (w.Value == nil) == (w.Env == nil):
			return nil, wrong(`needs either "value" or "env", and not both`)
		case w.Value != nil:
			e.value = *w.Value
			if utf8.RuneCountInString(e.value) < minLength {
				return nil, wrong("has a value shorter than %d characters. That would be found in ordinary text by chance", minLength)
			}
		default:
			e.value = os.Getenv(*w.Env)
			if e.value == "" {
				// The variable may well be set for one program and not another.
				e.problem = fmt.Errorf("the secret %q cannot be used, because the environment variable %s is not set for this program", name, *w.Env)
			} else if utf8.RuneCountInString(e.value) < minLength {
				return nil, wrong("comes from the environment variable %s, which holds fewer than %d characters. That would be found in ordinary text by chance", *w.Env, minLength)
			}
		}
		if w.Query != "" && !queryRE.MatchString(w.Query) {
			return nil, wrong(`has a "query" that is not the name of a query parameter: %q`, w.Query)
		}
		if w.Send != nil && !*w.Send {
			if len(w.Hosts) > 0 || w.Query != "" {
				return nil, wrong(`has "send": false, which means it is never sent, together with "hosts" or "query". Take one or the other out`)
			}
			e.NoSend = true
		}
		for _, host := range w.Hosts {
			plain, ok := readPlace(host)
			if !ok {
				return nil, wrong("has %q in hosts, which has to be a host name, such as api.example.com, one with a port, such as api.example.com:8443, or one such as *.example.com for all hosts under that name, with no https:// or path", host)
			}
			if !slices.Contains(e.Hosts, plain) {
				e.Hosts = append(e.Hosts, plain)
			}
		}
		if w.Address {
			if len(w.Hosts) > 0 || w.Query != "" || e.NoSend {
				return nil, wrong(`has "address": true, which means its value is the whole address and says where it goes, together with "hosts", "query" or "send": false. Take one or the other out`)
			}
			e.Address = true
			if e.value != "" {
				u, why := readAddress(e.value, allowPrivate)
				if why != "" {
					return nil, wrong(`has "address": true, but its value %s`, why)
				}
				e.Hosts = []string{Place(u)}
			}
		}
		entries[name] = e
	}
	return entries, nil
}

// readAddress reads a value that has to be a web address, and says what is wrong
// with one that cannot be used. That never quotes it.
func readAddress(value string, allowPrivate bool) (u *url.URL, wrong string) {
	u, err := url.Parse(value)
	switch {
	case err != nil || u.Host == "" || u.Hostname() == "" || u.Opaque != "" || strings.ContainsAny(value, " \t"):
		return nil, "is not a web address, such as https://chat.example.com/hooks/..."
	case u.Scheme != "https" && u.Scheme != "http":
		return nil, "does not begin with https://"
	case u.User != nil:
		return nil, "has a user name or password in front of the host, which igor does not send"
	case strings.Contains(value, "#"):
		return nil, "has a # in it, and what follows that is never sent"
	case strings.Trim(u.Path, "/") == "" && u.RawQuery == "":
		return nil, "is only a host, with nothing after it to keep secret"
	}
	if u.Scheme == "https" {
		return u, ""
	}
	if !allowPrivate {
		return nil, "is not https. Plain http is only for private addresses, with http.allow_private in the config"
	}
	// A name can only be looked up when the request is made, and is checked then.
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !IsPrivate(ip) {
		return nil, "is not https, and its host is not a private address. Plain http is only for those"
	}
	return u, ""
}

// cgnat is the carrier-grade NAT range, which netip does not class as private.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// IsPrivate reports whether addr is anything but an ordinary internet address:
// loopback, private-network, link-local (which includes cloud metadata endpoints)
// or another special range.
func IsPrivate(addr netip.Addr) bool {
	addr = addr.Unmap()
	return !addr.IsValid() ||
		addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		cgnat.Contains(addr)
}

// usualPorts are the ones that need not be written.
var usualPorts = map[string]string{"https": "443", "http": "80"}

// Place is the host of an address as it is written in a list of hosts: with its
// port, unless that is the usual one for the address.
func Place(u *url.URL) string {
	port := u.Port()
	if port == usualPorts[u.Scheme] {
		port = ""
	}
	return place(u.Hostname(), port)
}

func place(host, port string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.String() // an IPv6 address can be written in several ways
	}
	if port == "" {
		return host
	}
	return net.JoinHostPort(host, port)
}

// readPlace reads an entry of a list of hosts: a name or an IP address, which may
// have a port after it. An IPv6 address has to be in brackets then. A name can begin with
// *. to stand for all hosts under it.
func readPlace(text string) (string, bool) {
	text = strings.TrimSpace(text)
	host, port := text, ""
	if _, err := netip.ParseAddr(text); err != nil {
		inner, bracketed := strings.CutPrefix(text, "[")
		inner, closed := strings.CutSuffix(inner, "]")
		switch {
		case bracketed && closed:
			host = inner
		case strings.Contains(text, ":"):
			if host, port, err = net.SplitHostPort(text); err != nil {
				return "", false
			}
			n, err := strconv.ParseUint(port, 10, 16)
			if err != nil || n == 0 {
				return "", false
			}
			port = strconv.FormatUint(n, 10)
		}
		ip, err := netip.ParseAddr(host)
		if strings.HasPrefix(text, "[") && (err != nil || !ip.Is6()) {
			return "", false
		}
		if err != nil && strings.ContainsAny(strings.TrimPrefix(host, "*."), "/:*?#@[] \t") {
			return "", false
		}
	}
	if strings.Trim(host, ".") == "" {
		return "", false
	}
	if wild := place(host, ""); strings.HasPrefix(wild, "*") && !wildcardRE.MatchString(wild) {
		return "", false
	}
	return place(host, port), true
}
