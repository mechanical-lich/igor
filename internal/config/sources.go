package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A source is a repository of plugins and libraries that igor can install from.
// Only the user adds one, in the config or with igor -add-source.

// Source is one of them.
type Source struct {
	Name    string
	Address string
}

// Sources are those that the config adds, in the order in which it has them: a name
// is looked for in one after the other.
type Sources []Source

const (
	// OfficialSource is the name of the one that is built in.
	OfficialSource = "official"
	// OfficialAddress is where that is.
	OfficialAddress = "https://github.com/mechanical-lich/igors-bookshelf"
)

// The folders of a repository. A source cannot have the name of one, as
// "libs/discord" says which kind of thing is meant.
const (
	PluginsFolder   = "plugins"
	LibrariesFolder = "libs"
)

var sourceNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// CheckSourceName returns what is wrong with a name for a source.
func CheckSourceName(name string) error {
	switch {
	case name == OfficialSource:
		return fmt.Errorf("the name %q belongs to the source that is built in, so that no other can pass for it", name)
	case name == PluginsFolder || name == LibrariesFolder:
		return fmt.Errorf("a source cannot be called %q, which is a folder in every repository", name)
	case !sourceNameRE.MatchString(name):
		return fmt.Errorf("%q cannot be the name of a source: use small letters, digits, - and _, 40 at most", name)
	}
	return nil
}

// UnmarshalJSON reads an object. A map would lose the order.
func (s *Sources) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	members, err := membersOf(data)
	if err != nil {
		return errors.New(`plugin_sources has to be an object of names and addresses, such as {"friends": "https://github.com/someone/their-plugins"}`)
	}
	*s = nil
	for _, m := range members {
		var address string
		if json.Unmarshal(data[m.value:m.end], &address) != nil {
			return fmt.Errorf("plugin_sources: the address of %q has to be text in quotes", m.name)
		}
		if slices.ContainsFunc(*s, func(other Source) bool { return other.Name == m.name }) {
			return fmt.Errorf("plugin_sources has %q twice", m.name)
		}
		*s = append(*s, Source{m.name, address})
	}
	return nil
}

// MarshalJSON writes what UnmarshalJSON reads.
func (s Sources) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, source := range s {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(quoteJSON(source.Name) + ":" + quoteJSON(source.Address))
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// SourceDir is where igor keeps the record of what was installed, and copies of the
// lists of what the sources have. No plugin can reach it.
func (c *Config) SourceDir() string { return filepath.Join(c.Home, "sources") }

// PlaceOf is a source with its address understood.
type PlaceOf struct {
	Source
	Place Address
}

// AllSources lists the sources to look in, in order: the official one, unless it is
// turned off, and then those in the config.
func (c *Config) AllSources() []PlaceOf {
	var out []PlaceOf
	if c.OfficialSource {
		if at, err := ParseAddress("", OfficialAddress); err == nil {
			out = append(out, PlaceOf{Source{OfficialSource, OfficialAddress}, at})
		}
	}
	for _, s := range c.PluginSources {
		if at, err := ParseAddress(c.baseDir, s.Address); err == nil { // checked when the config was read
			out = append(out, PlaceOf{s, at})
		}
	}
	return out
}

func (c *Config) checkSources() error {
	for _, s := range c.PluginSources {
		if err := CheckSourceName(s.Name); err != nil {
			return fmt.Errorf("plugin_sources: %w", err)
		}
		at, err := ParseAddress(c.baseDir, s.Address)
		if err != nil {
			return fmt.Errorf("plugin_sources: %s: %w", s.Name, err)
		}
		if at.Name != "" {
			return fmt.Errorf("plugin_sources: %s: %s is the folder of one plugin or library, and a source is a whole repository: %s", s.Name, s.Address, at.Repository)
		}
		if at.Local && inside(realPath(c.Workspace), realPath(at.Base)) {
			return fmt.Errorf("plugin_sources: %s: the folder %s is inside the workspace, where plugins and the model could change it", s.Name, at.Base)
		}
	}
	return nil
}

// -----------------------------------------------------------------------------
// Addresses
// -----------------------------------------------------------------------------

// Address is where a repository is, or the folder of one item in a repository.
type Address struct {
	// Repository is the address of the repository as a person would write it, and Base
	// that under which its files are: an https address, or a folder on this computer.
	// Neither ends in a slash.
	Repository string
	Base       string
	Local      bool
	// Folder and Name are set if it is that of one item: PluginsFolder or
	// LibrariesFolder, and the item's name.
	Folder, Name string
}

// IsAddress reports whether a text is meant as an address and not as a name. A folder
// has to begin with ./, ../, / or ~/, because "a/b" is a name from a source.
func IsAddress(text string) bool {
	return strings.Contains(text, "://") || text == "." || text == ".." || text == "~" ||
		strings.HasPrefix(text, "./") || strings.HasPrefix(text, "../") || strings.HasPrefix(text, "~/") || filepath.IsAbs(text)
}

const acceptedGitHub = "https://github.com/OWNER/REPOSITORY, or the same with /tree/BRANCH-TAG-OR-COMMIT, and after that perhaps /plugins/NAME or /libs/NAME"

var (
	gitHubNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
	urlPathRE    = regexp.MustCompile(`^[A-Za-z0-9_.~/+@-]*$`)
	itemNameRE   = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

// ParseAddress understands an address: https, or a folder, which is taken from
// baseDir if it is relative. It looks at nothing but the text.
func ParseAddress(baseDir, text string) (Address, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Address{}, errors.New("the address is empty")
	}
	if !strings.Contains(text, "://") {
		if text == "~" || strings.HasPrefix(text, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return Address{}, err
			}
			text = filepath.Join(home, strings.TrimPrefix(text, "~"))
		}
		folder, err := absolute(baseDir, text)
		return Address{Repository: folder, Base: folder, Local: true}, err
	}
	u, err := url.Parse(text)
	if err != nil {
		return Address{}, fmt.Errorf("%q is not a web address", text)
	}
	switch {
	case u.Scheme != "https":
		return Address{}, fmt.Errorf("%s: only https addresses and folders on this computer are accepted, not %s", text, u.Scheme)
	case u.User != nil:
		return Address{}, errors.New("an address with a user name or password in it is not accepted. Private repositories are not supported: clone it, and use the folder")
	case u.Hostname() == "":
		return Address{}, fmt.Errorf("%s has no host", text)
	case strings.ContainsAny(text, "?#"):
		return Address{}, fmt.Errorf("%s: an address cannot have a ? or # in it", text)
	case !urlPathRE.MatchString(u.EscapedPath()):
		return Address{}, fmt.Errorf("%s: the path can only have letters, digits and _ . ~ / + @ -", text)
	}
	var parts []string
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." {
			return Address{}, fmt.Errorf("%s: an address cannot have . or .. in its path", text)
		}
		if part != "" {
			parts = append(parts, part)
		}
	}
	host := strings.ToLower(u.Host)
	if host == "github.com" || host == "www.github.com" {
		return gitHub(text, parts)
	}
	a := Address{}
	parts = a.takeItem(parts)
	a.Base = strings.TrimSuffix("https://"+host+"/"+strings.Join(parts, "/"), "/")
	a.Repository = a.Base
	return a, nil
}

// takeItem takes the folder of an item from the end of a path.
func (a *Address) takeItem(parts []string) (rest []string) {
	n := len(parts)
	if n < 2 || parts[n-2] != PluginsFolder && parts[n-2] != LibrariesFolder || !itemNameRE.MatchString(parts[n-1]) {
		return parts
	}
	a.Folder, a.Name = parts[n-2], parts[n-1]
	return parts[:n-2]
}

// gitHub translates the address of a page to where GitHub serves the files. Without
// a branch that is HEAD, which is the default branch.
func gitHub(text string, parts []string) (Address, error) {
	wrong := fmt.Errorf("%s is not an address on GitHub that igor understands. It accepts %s", text, acceptedGitHub)
	if len(parts) < 2 {
		return Address{}, wrong
	}
	owner, repo := parts[0], strings.TrimSuffix(parts[1], ".git")
	if !gitHubNameRE.MatchString(owner) || !gitHubNameRE.MatchString(repo) || repo == "." || repo == ".." {
		return Address{}, wrong
	}
	a := Address{Repository: "https://github.com/" + owner + "/" + repo}
	ref := "HEAD"
	if rest := parts[2:]; len(rest) > 0 {
		if rest[0] != "tree" {
			return Address{}, wrong
		}
		// A branch can have slashes in its name, so what is not an item is all of it.
		if rest = a.takeItem(rest[1:]); len(rest) == 0 {
			return Address{}, wrong
		}
		ref = strings.Join(rest, "/")
		a.Repository += "/tree/" + ref
	}
	a.Base = "https://raw.githubusercontent.com/" + path.Join(owner, repo, ref)
	return a, nil
}

// -----------------------------------------------------------------------------
// Changing the config file
// -----------------------------------------------------------------------------

const sourcesKey = "plugin_sources"

// member is where one member of a JSON object is in its text.
type member struct {
	name            string
	key, value, end int
}

// membersOf finds the members of an object.
func membersOf(data []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("it is not a JSON object")
	}
	var out []member
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		m := member{name: t.(string)}
		// The key ends here. Its text cannot be longer than from the end of the member
		// before, so its first quote after that is where it begins.
		from := int64(bytes.IndexByte(data, '{') + 1)
		if len(out) > 0 {
			from = int64(out[len(out)-1].end)
		}
		m.key = int(from) + bytes.IndexByte(data[from:], '"')
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		m.end = int(dec.InputOffset())
		m.value = m.end - len(raw)
		out = append(out, m)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return out, nil
}

func quoteJSON(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // text always works
	return strings.TrimSpace(b.String())
}

// addMember puts a member at the end of an object, laid out as the first one is.
// inner is the white space to put in front of it if there is none to go by, and
// outer that in front of the closing bracket.
func addMember(data []byte, name, value, inner, outer string) ([]byte, error) {
	members, err := membersOf(data)
	if err != nil {
		return nil, err
	}
	text := quoteJSON(name) + ": " + value
	if len(members) == 0 {
		return []byte("{" + inner + text + outer + "}"), nil
	}
	open := bytes.IndexByte(data, '{') + 1
	last := members[len(members)-1]
	return slices.Concat(data[:last.end], []byte(","), data[open:members[0].key], []byte(text), data[last.end:]), nil
}

// AddSource adds a source to a config file. Only the text of the new entry is put in,
// at the place where it belongs, and everything else stays as it is, to the last
// space: people write this file by hand. The outcome is read as a config before it
// takes the place of the file, which happens in one step.
func AddSource(file, name, address string) error {
	if err := CheckSourceName(name); err != nil {
		return err
	}
	return editSources(file, func(data []byte) ([]byte, error) {
		top, at, err := findSources(data)
		if err != nil {
			return nil, err
		}
		outer := "\n"
		if len(top) > 0 {
			outer = string(data[bytes.IndexByte(data, '{')+1 : top[0].key])
		}
		step := ""
		if i := strings.LastIndexByte(outer, '\n'); i >= 0 {
			if step = outer[i+1:]; step == "" {
				step = "  "
			}
		}
		if at == nil {
			entry := "{" + outer + step + quoteJSON(name) + ": " + quoteJSON(address) + outer + "}"
			if len(top) == 0 {
				entry = "{\n    " + quoteJSON(name) + ": " + quoteJSON(address) + "\n  }"
			}
			return addMember(data, sourcesKey, entry, "\n  ", "\n")
		}
		there, err := membersOf(data[at.value:at.end])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", sourcesKey, err)
		}
		if slices.ContainsFunc(there, func(m member) bool { return m.name == name }) {
			return nil, fmt.Errorf("there is a source called %q already. To give it another address, remove it first: igor -remove-source %s", name, name)
		}
		entry, err := addMember(data[at.value:at.end], name, quoteJSON(address), outer+step, outer)
		if err != nil {
			return nil, err
		}
		return slices.Concat(data[:at.value], entry, data[at.end:]), nil
	})
}

// RemoveSource takes a source out of a config file in the same way.
func RemoveSource(file, name string) error {
	if name == OfficialSource {
		return fmt.Errorf(`the source %q is built in. To turn it off, put "official_source": false in %s`, name, file)
	}
	return editSources(file, func(data []byte) ([]byte, error) {
		_, at, err := findSources(data)
		if err != nil {
			return nil, err
		}
		var there []member
		if at != nil {
			if there, err = membersOf(data[at.value:at.end]); err != nil {
				return nil, fmt.Errorf("%s: %w", sourcesKey, err)
			}
		}
		i := slices.IndexFunc(there, func(m member) bool { return m.name == name })
		if i < 0 {
			return nil, fmt.Errorf("there is no source called %q in %s", name, file)
		}
		from, to := there[i].key, there[i].end
		switch {
		case i > 0: // with the comma before it
			from = there[i-1].end
		case len(there) > 1:
			to = there[1].key
		default:
			from, to = 1, at.end-at.value-1 // all between the brackets
		}
		return slices.Concat(data[:at.value+from], data[at.value+to:]), nil
	})
}

// findSources returns the members of the config, and the one with the sources if
// there is one. Go reads "Plugin_Sources" as the same setting.
func findSources(data []byte) (top []member, at *member, err error) {
	if top, err = membersOf(data); err != nil {
		return nil, nil, err
	}
	for i, m := range top {
		if !strings.EqualFold(m.name, sourcesKey) {
			continue
		}
		if at != nil {
			return nil, nil, fmt.Errorf("it has %s twice, so put that right by hand first", sourcesKey)
		}
		at = &top[i]
	}
	return top, at, nil
}

func editSources(file string, edit func([]byte) ([]byte, error)) error {
	// A link stays one, and what it leads to is changed.
	if real, err := filepath.EvalSymlinks(file); err == nil {
		file = real
	}
	mode := os.FileMode(0o600)
	data, err := os.ReadFile(file)
	switch {
	case errors.Is(err, os.ErrNotExist):
		data = []byte("{}\n")
	case err != nil:
		return err
	default:
		// What cannot be read now must not be made worse.
		if _, _, err := Load(file); err != nil {
			return fmt.Errorf("the config has a mistake in it, which has to be put right first: %w", err)
		}
		info, err := os.Stat(file)
		if err != nil {
			return err
		}
		mode = info.Mode().Perm()
	}
	changed, err := edit(data)
	if err != nil {
		return err
	}
	if !bytes.HasSuffix(changed, []byte("\n")) && bytes.HasSuffix(data, []byte("\n")) {
		changed = append(changed, '\n')
	}

	// Beside the file, so that relative paths in it mean the same when it is tried.
	tmp, err := os.CreateTemp(filepath.Dir(file), ".igor-config-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(changed)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if closed := tmp.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	if _, _, err := Load(tmp.Name()); err != nil {
		return errors.New(strings.ReplaceAll(err.Error(), tmp.Name(), file))
	}
	if now, err := os.ReadFile(file); err == nil && !bytes.Equal(now, data) {
		return fmt.Errorf("%s was changed by something else at the same moment, so nothing was done. Try again", file)
	}
	return os.Rename(tmp.Name(), file)
}
