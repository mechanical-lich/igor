package shelf

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const (
	// maxIndex is the largest list that is read, and maxInstall how much one install
	// may fetch in all, lists included. One file may be as large as
	// limits.max_file_bytes, since a larger one could not be read in the workspace.
	maxIndex   = 4 << 20
	maxInstall = 16 << 20
)

// fetchTime is how long all the fetching for one command may take. A variable for tests.
var fetchTime = 2 * time.Minute

// Roots are the authorities that igor trusts when it fetches, or nil for those of the
// system. Only tests set it, for servers with a certificate of their own.
var Roots *x509.CertPool

// errNotThere means that a repository was reached and does not have the file.
var errNotThere = errors.New("there is no such file")

// place is a repository to get something from.
type place struct {
	config.Address
	source string // its name if it is one of the config's
	// indexed is false for the folder of one item, for which no list is read.
	indexed bool
	// lone is set for a folder on this computer that is in no repository.
	lone bool
}

var official, _ = config.ParseAddress("", config.OfficialAddress)

// official goes by where it is, so that no other can pass for it.
func (p place) official() bool { return !p.Local && p.Base == official.Base }

// remoteThirdParty is a place that others can change at any time.
func (p place) remoteThirdParty() bool { return !p.Local && !p.official() }

func (p place) String() string {
	switch {
	case p.official():
		return "official, " + p.Repository
	case p.Local && p.source != "":
		return "third-party, " + p.source + ", the folder " + p.Repository + " on this computer"
	case p.Local:
		return "third-party, the folder " + p.Repository + " on this computer"
	case p.source != "":
		return "THIRD-PARTY, " + p.source + ", " + p.Repository
	}
	return "THIRD-PARTY, " + p.Repository + ", which is not among your sources"
}

// short is what to call it in an error.
func (p place) short() string {
	if p.source != "" {
		return p.source
	}
	return p.Repository
}

func (p place) path(kind Kind, name, file string) string {
	if p.lone {
		return file
	}
	return kind.folder() + "/" + name + "/" + file
}

// fetcher gets files for one command, and keeps count of how much that is.
type fetcher struct {
	client  *http.Client
	maxFile int64
	left    int64
}

func (s *Shelf) fetcher() *fetcher {
	return &fetcher{sandbox.FetchClient(s.cfg.HTTP, Roots), s.cfg.Limits.MaxFileBytes, maxInstall}
}

// get reads one file of a repository. path is made of names that have been checked.
func (f *fetcher) get(ctx context.Context, p place, path string, most int64) (text string, err error) {
	most = min(most, f.left)
	if p.Local {
		root, err := os.OpenRoot(p.Base)
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("there is no folder %s", p.Base)
		}
		if err != nil {
			return "", err
		}
		defer root.Close()
		text, err = readLocal(root, path, most)
		if err != nil {
			return "", fmt.Errorf("%s in %s: %w", path, p.Base, err)
		}
	} else if text, err = f.download(ctx, p.Base+"/"+path, most); err != nil {
		return "", fmt.Errorf("%s from %s: %w", path, p.short(), err)
	}
	f.left -= int64(len(text))
	return text, nil
}

func tooLarge(most int64) error {
	return fmt.Errorf("it is larger than the %d bytes that are allowed", most)
}

func readLocal(root *os.Root, path string, most int64) (string, error) {
	path = filepath.FromSlash(path)
	info, err := root.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", errNotThere
	case err != nil:
		return "", err
	case !info.Mode().IsRegular():
		return "", errors.New("it is not an ordinary file")
	case info.Size() > most:
		return "", tooLarge(most)
	}
	file, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return readUpTo(file, most)
}

func readUpTo(from io.Reader, most int64) (string, error) {
	data, err := io.ReadAll(io.LimitReader(from, most+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > most {
		return "", tooLarge(most)
	}
	return string(data), nil
}

func (f *fetcher) download(ctx context.Context, address string, most int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "igor")
	resp, err := f.client.Do(req)
	if err != nil {
		if wrapped := (*url.Error)(nil); errors.As(err, &wrapped) {
			err = wrapped.Err
		}
		return "", fmt.Errorf("it could not be fetched: %s", tasks.OneLine(err.Error(), 300))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return "", errNotThere
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("the server answered with status %d", resp.StatusCode)
	}
	text, err := readUpTo(resp.Body, most)
	if err != nil {
		return "", fmt.Errorf("it could not be fetched: %w", err)
	}
	return text, nil
}

// index reads the list of a repository. errNotThere means that it has none.
func (f *fetcher) index(ctx context.Context, p place) (*Index, error) {
	text, err := f.get(ctx, p, IndexFile, maxIndex)
	if err != nil {
		return nil, err
	}
	x, err := ReadIndex([]byte(text))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.short(), err)
	}
	return x, nil
}

// fetched is an item as it came from a repository. Nothing of it has been run.
type fetched struct {
	place place
	kind  Kind
	name  string
	entry *Entry            // from the list, or nil without one
	files map[string]string // by name
}

// item gets the files of an item, and compares them with the fingerprints if there is a
// list, x.
func (f *fetcher) item(ctx context.Context, p place, x *Index, kind Kind, name string) (*fetched, error) {
	it := &fetched{place: p, kind: kind, name: name, files: map[string]string{}}
	files := append(filesOf(kind, name), readmeFile)
	if x != nil {
		if it.entry = x.find(kind, name); it.entry == nil {
			return nil, fmt.Errorf("%s has no %s called %s", p.short(), kind, name)
		}
		if !it.entry.Readme {
			files = files[:len(files)-1]
		}
	}
	for _, file := range files {
		text, err := f.get(ctx, p, p.path(kind, name, file), f.maxFile)
		if errors.Is(err, errNotThere) && file == readmeFile && x == nil {
			continue
		}
		if err != nil {
			return nil, err
		}
		if x != nil && sum(text) != it.entry.Files[file] {
			return nil, fmt.Errorf("%s from %s does not match its fingerprint in the list of the repository, so it is refused. "+
				"Either its owner changed it and did not write the list again, or something changed it on the way. If it was published only just now, try again in ten minutes", p.path(kind, name, file), p.short())
		}
		it.files[file] = text
	}
	return it, nil
}

// requires is which libraries it asks for, going by its code where that can be read.
func (it *fetched) requires() (map[string]string, error) {
	if it.kind == Library {
		m, err := libraryRequires(it.files[it.name+".json"])
		if err != nil {
			return nil, fmt.Errorf("%s.json of the library %s: %w", it.name, it.name, err)
		}
		return m, nil
	}
	if r := plugin.RequiresIn(it.files[it.name+".bas"]); r != nil || it.entry == nil {
		return r, nil
	}
	return it.entry.Requires, nil
}

// texts are its files by their path in the workspace, without the README.
func (it *fetched) texts() map[string]string {
	out := map[string]string{}
	for _, file := range filesOf(it.kind, it.name) {
		out[target(it.kind, it.name, file)] = it.files[file]
	}
	return out
}

// locate finds out what the folder of an address on this computer is.
func locate(a config.Address, source string) (place, error) {
	p := place{Address: a, source: source, indexed: a.Name == ""}
	if !a.Local {
		return p, nil
	}
	is := func(parts ...string) bool {
		info, err := os.Stat(filepath.Join(append([]string{a.Base}, parts...)...))
		return err == nil && info.Mode().IsRegular()
	}
	if info, err := os.Stat(a.Base); err != nil || !info.IsDir() {
		return p, fmt.Errorf("there is no folder %s", a.Base)
	}
	if is(IndexFile) {
		return p, nil
	}
	name := filepath.Base(a.Base)
	if !is(name + ".bas") {
		if source != "" {
			return p, nil // an empty one, for now
		}
		return p, fmt.Errorf("%s is neither a repository, which has an %s (igor -index writes it), nor the folder of a plugin or library, which has a %s.bas", a.Base, IndexFile, name)
	}
	p.indexed = false
	folder := filepath.Base(filepath.Dir(a.Base))
	if folder == config.PluginsFolder || folder == config.LibrariesFolder {
		p.Folder, p.Name = folder, name
		p.Base = filepath.Dir(filepath.Dir(a.Base))
		p.Repository = p.Base
		return p, nil
	}
	p.lone, p.Name, p.Folder = true, name, config.PluginsFolder
	if is(name + ".json") {
		p.Folder = config.LibrariesFolder
	}
	return p, nil
}

func trimmed(err error) string { return strings.TrimSpace(err.Error()) }
