package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/mechanical-lich/igor/internal/commands"
	"github.com/mechanical-lich/igor/internal/sandbox"
)

// Script is the text of one file that a plugin is made of.
type Script struct {
	Path string // in the workspace
	Text string
}

// Version is exactly the code that a fingerprint stands for: the plugin's own
// script and then every script it imports, directly or not, each followed by its
// manifest if it has one. A built-in tool has only the fingerprint.
type Version struct {
	Fingerprint string
	Scripts     []Script
	// Commands are the user's commands that the code uses, as they were defined
	// when it was approved. They are only here on the way to such a record, and are
	// no part of the fingerprint; see WithCommands.
	Commands []commands.Approved
}

// File is the plugin's own script, or "" if the version has no code.
func (v Version) File() string {
	if len(v.Scripts) == 0 {
		return ""
	}
	return v.Scripts[0].Path
}

// Text returns the text of one of the scripts.
func (v Version) Text(path string) (string, bool) {
	for _, s := range v.Scripts {
		if s.Path == path {
			return s.Text, true
		}
	}
	return "", false
}

// Intact reports whether the scripts are the ones the fingerprint was made from.
func (v Version) Intact() bool {
	return len(v.Scripts) > 0 && FingerprintOf(v.Scripts) == v.Fingerprint
}

// FingerprintOf is the fingerprint of a plugin made of these scripts, its own
// first.
func FingerprintOf(scripts []Script) string {
	v := Version{Scripts: scripts}
	hash, _ := gather(scripts[0].Text, v.read)
	return fingerprint(hash)
}

func (v Version) read(path string) (string, error) {
	if text, ok := v.Text(path); ok {
		return text, nil
	}
	return "", fmt.Errorf("there is no such script: %w", fs.ErrNotExist)
}

// libraries returns the scripts it imports.
func (v Version) libraries() map[string]library {
	_, libs := gather(v.Scripts[0].Text, v.read)
	return libs
}

// Sum identifies the text of one file.
func Sum(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// Source is a plugin file that has been read but not run.
type Source struct {
	Version
	// Paths is the plugin's file and then every script it imports and the manifest
	// of each, whether or not there is such a file.
	Paths []string

	libs map[string]library
	hash [32]byte
}

// MayDefine reports whether the plugin could be the tool with this name. Only
// running manifest() would tell for sure, so this goes by the file's name and
// by whether the name appears in it as a string.
func (s *Source) MayDefine(name string) bool {
	return s.File() == ownPath(name) || strings.Contains(s.Scripts[0].Text, `"`+name+`"`)
}

func ownPath(name string) string { return Dir + "/" + name + ".bas" }

func readSource(sb *sandbox.Sandbox, file string) (Source, error) { return readWith(sb.ReadFile, file) }

func readWith(read func(path string) (string, error), file string) (Source, error) {
	text, err := read(file)
	if err != nil {
		return Source{}, err
	}
	src := Source{Version: Version{Scripts: []Script{{file, text}}}, Paths: []string{file}}
	src.hash, src.libs = gather(text, read)
	src.Fingerprint = fingerprint(src.hash)
	for _, name := range slices.Sorted(maps.Keys(src.libs)) {
		src.Paths = append(src.Paths, libPath(name), manifestPath(name))
		lib := src.libs[name]
		if lib.err == nil {
			src.Scripts = append(src.Scripts, Script{libPath(name), lib.source})
		}
		if lib.described && lib.unread == nil {
			src.Scripts = append(src.Scripts, Script{manifestPath(name), lib.manifest})
		}
	}
	return src, nil
}

// Read returns the code of the plugin with a tool name as it is now, without
// running any of it. file is where the plugin was before, if that is known; it
// is the one looked at if it is still there.
func Read(sb *sandbox.Sandbox, name, file string) (Version, bool) {
	if file != "" {
		if src, err := readSource(sb, file); err == nil {
			return src.Version, true
		}
	}
	names, _ := sb.List(Dir)
	says := regexp.MustCompile(`(?i)"name"\s*:\s*"` + regexp.QuoteMeta(name) + `"`)
	for _, f := range names {
		if !strings.HasSuffix(f, ".bas") {
			continue
		}
		if src, err := readSource(sb, Dir+"/"+f); err == nil && says.MatchString(src.Scripts[0].Text) {
			return src.Version, true
		}
	}
	src, err := readSource(sb, ownPath(name))
	return src.Version, err == nil
}

var importRE = regexp.MustCompile(`(?i)\bimport\s*"([^"]+)"`)

func libPath(name string) string { return LibDir + "/" + name + ".bas" }

// manifestPath is where the manifest of a library is, if it has one; see library.go.
func manifestPath(name string) string { return LibDir + "/" + name + ".json" }

// ManifestOf is where the manifest of a library is, given the path of its script. ok
// is false for a script that is not a library.
func ManifestOf(script string) (path string, ok bool) {
	name, isScript := strings.CutSuffix(script, ".bas")
	return name + ".json", isScript && strings.HasPrefix(name, LibDir+"/")
}

// IsManifest reports whether a path is where the manifest of a library would be.
func IsManifest(path string) bool {
	path = strings.ToLower(path)
	return strings.HasPrefix(path, LibDir+"/") && strings.HasSuffix(path, ".json")
}

// library is a script that a plugin imports, as it was when it was read.
type library struct {
	source string
	err    error

	described bool   // it has a manifest
	manifest  string // the text of that
	unread    error  // why that could not be read
}

// gather reads every script a plugin imports, directly or through another
// import, and returns them with a hash of them and the plugin's own text.
// Code moved into plugins/lib is as much a part of what the plugin does as its
// own file, so editing it there must count as changing the plugin. The search
// may also match an import inside a comment or string, which only makes the
// hash cover a file it did not need to.
//
// The manifest of a library counts as well: it says which arguments are names of
// secrets, and so what the user is asked to approve. A library without one adds
// nothing for it, which keeps approvals from before there were manifests.
//
// The plugin must then be loaded from what is returned here and not from the
// files. They may be changed at any moment, and code that was not hashed would
// run as the version the user approved.
func gather(src string, read func(path string) (string, error)) (hash [32]byte, libs map[string]library) {
	h := sha256.New()
	libs = map[string]library{}
	var add func(string)
	add = func(text string) {
		// The length keeps one file's end from running into the next.
		fmt.Fprintf(h, "%d\n%s", len(text), text)
		for _, m := range importRE.FindAllStringSubmatch(text, -1) {
			name := m[1]
			if _, seen := libs[name]; seen || !nameRE.MatchString(name) {
				continue
			}
			var lib library
			lib.source, lib.err = read(libPath(name))
			if lib.err == nil {
				lib.manifest, lib.unread = read(manifestPath(name))
				lib.described = !errors.Is(lib.unread, fs.ErrNotExist)
			}
			libs[name] = lib
			if lib.err != nil {
				lib.source = "missing"
			}
			fmt.Fprintf(h, "\n%s\n", name)
			if lib.described {
				fmt.Fprintf(h, "manifest %d\n%s\n", len(lib.manifest), lib.manifest)
			}
			add(lib.source)
		}
	}
	add(src)
	return [32]byte(h.Sum(nil)), libs
}

func fingerprint(hash [32]byte) string { return hex.EncodeToString(hash[:8]) }
