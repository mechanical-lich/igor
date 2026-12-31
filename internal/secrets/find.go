package secrets

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// form is one way in which a value can be written.
type form struct{ name, value, text string }

// formsOf returns a value as it is, in base64 and URL-encoded, which is how it
// is commonly sent, and as it looks inside JSON, which is how igor writes maps
// and records.
func formsOf(value string) []string {
	forms := []string{value}
	add := func(text string) {
		if text != "" && !slices.Contains(forms, text) {
			forms = append(forms, text)
		}
	}
	for _, escaped := range []string{url.QueryEscape(value), url.PathEscape(value)} {
		add(escaped)
		add(hexRE.ReplaceAllStringFunc(escaped, strings.ToLower))
	}
	if quoted, err := json.Marshal(value); err == nil {
		add(string(quoted[1 : len(quoted)-1]))
	}
	var plain strings.Builder
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	if enc.Encode(value) == nil {
		quoted := strings.TrimSuffix(plain.String(), "\n")
		add(quoted[1 : len(quoted)-1])
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		add(enc.EncodeToString([]byte(value)))
		add(enc.WithPadding(base64.NoPadding).EncodeToString([]byte(value)))
		// Inside a longer text, such as the "user:key" of a Basic header, the
		// same characters come out in one of three ways, depending on what is
		// before them. These are the parts that depend on nothing else.
		for before := range 3 {
			text := enc.WithPadding(base64.NoPadding).EncodeToString(append(make([]byte, before), value...))
			from := (before*8 + 5) / 6
			to := (before + len(value)) * 8 / 6
			add(text[from:to])
		}
	}
	return forms
}

// minPart is the shortest piece of an address that is looked for by itself. A
// webhook's token is longer, and an ordinary word such as "webhooks" is shorter.
const minPart = 16

// parts returns the value and, for an address, the pieces that would give it away
// as well: a service can answer with the token alone, or quote the address without
// its https.
func (k known) parts() []string {
	parts := []string{k.value}
	u, err := url.Parse(k.value)
	if !k.address || err != nil {
		return parts
	}
	_, rest, _ := strings.Cut(k.value, "://")
	parts = append(parts, rest)
	pieces := append(strings.Split(u.Path, "/"), u.RequestURI())
	for _, values := range u.Query() {
		pieces = append(pieces, values...)
	}
	for _, piece := range pieces {
		// A long number is an id, which other things may well mention.
		if len(piece) >= minPart && strings.Trim(piece, "0123456789") != "" && !slices.Contains(parts, piece) {
			parts = append(parts, piece)
		}
	}
	return parts
}

var hexRE = regexp.MustCompile(`%[0-9A-F]{2}`)

// prepare works out what to look for. Call it with the lock held.
func (s *Store) prepare() {
	s.forms = nil
	for _, k := range s.known {
		for _, part := range k.parts() {
			for _, text := range formsOf(part) {
				s.forms = append(s.forms, form{k.name, k.value, text})
			}
		}
	}
	// The longest first, so that a value which begins like another is not
	// blanked only in part.
	slices.SortStableFunc(s.forms, func(a, b form) int { return cmp.Compare(len(b.text), len(a.text)) })
	var pairs []string
	for _, f := range s.forms {
		pairs = append(pairs, f.text, "[secret "+f.name+"]")
	}
	s.replacer = strings.NewReplacer(pairs...)
}

// Blank replaces every secret in a text with a marker that names it.
func (s *Store) Blank(text string) string {
	s.mu.Lock()
	s.refresh()
	replacer := s.replacer
	s.mu.Unlock()
	if replacer == nil || text == "" {
		return text
	}
	return replacer.Replace(text)
}

// TrimPartial takes the beginning of a secret off the end of a text that was cut
// there. Blank finds only whole ones.
func (s *Store) TrimPartial(text string) string {
	s.mu.Lock()
	s.refresh()
	forms := s.forms
	s.mu.Unlock()
	most := 0
	for _, f := range forms {
		for n := min(len(f.text)-1, len(text)); n > most; n-- {
			if strings.HasSuffix(text, f.text[:n]) {
				most = n
			}
		}
	}
	return text[:len(text)-most]
}

// BlankAll is Blank for every text inside a value made of maps and arrays. It
// returns a copy.
func (s *Store) BlankAll(value any) any {
	switch v := value.(type) {
	case string:
		return s.Blank(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = s.BlankAll(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[s.Blank(key)] = s.BlankAll(item)
		}
		return out
	}
	return value
}

// Found is the secrets that a text contains.
type Found struct{ secrets []foundSecret }

type foundSecret struct {
	name string
	// from are the secrets there are now with this value. There are none if the
	// user has removed it, and then it may not be sent anywhere.
	from []Secret
}

// Find looks for secrets in some texts.
func (s *Store) Find(texts ...string) Found {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	var found Found
	seen := map[string]bool{}
	for _, f := range s.forms {
		if seen[f.value] || !slices.ContainsFunc(texts, func(t string) bool { return strings.Contains(t, f.text) }) {
			continue
		}
		seen[f.value] = true
		one := foundSecret{name: f.name}
		// The same key may be listed twice, for a service that takes it in the
		// header in one place and in the address in another.
		for _, k := range s.known {
			if e, ok := s.entries[k.name]; ok && k.value == f.value {
				one.from = append(one.from, e.Secret)
			}
		}
		found.secrets = append(found.secrets, one)
	}
	return found
}

// None reports whether there are no secrets in it.
func (f Found) None() bool { return len(f.secrets) == 0 }

// Names lists them for a message.
func (f Found) Names() string {
	var names []string
	for _, s := range f.secrets {
		names = append(names, s.name)
	}
	return strings.Join(names, ", ")
}

// CheckHost returns an error if any of them may not be sent to the host and port
// of an address.
func (f Found) CheckHost(u *url.URL) error {
	for _, s := range f.secrets {
		if slices.ContainsFunc(s.from, func(one Secret) bool { return one.Allows(u) }) {
			continue
		}
		if len(s.from) == 0 {
			return fmt.Errorf("refused, because the request contains the secret %s, which is not in the user's secrets.json now", s.name)
		}
		if !slices.ContainsFunc(s.from, func(one Secret) bool { return !one.NoSend }) {
			return fmt.Errorf(`refused, because the request contains the secret %s, which may not be sent anywhere: it has "send": false in secrets.json. Use it only inside the plugin. Only the user can change that`, s.name)
		}
		var places []string
		for _, one := range s.from {
			places = append(places, one.Hosts...)
		}
		slices.Sort(places)
		return fmt.Errorf("refused, because the request contains the secret %s, which may not be sent to %s. It may be sent to: %s. Only the user can change that",
			s.name, Place(u), strings.Join(slices.Compact(places), ", "))
	}
	return nil
}
