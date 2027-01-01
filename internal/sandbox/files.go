package sandbox

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

// savingPrefix begins the name of a file that is still being written; see
// replaceFile. Such files are igor's own: scripts can neither list nor name
// them, and as they do not end in .bas none is ever taken for a plugin.
const savingPrefix = ".igor-saving-"

// abandonedAfter is when a file with such a name must have been left behind by
// a program that was killed. Writing one takes a moment.
const abandonedAfter = time.Hour

func isSaving(name string) bool {
	// Some file systems do not tell upper from lower case.
	return strings.HasPrefix(strings.ToLower(name), savingPrefix)
}

// cleanPath turns a script-supplied path into one relative to the workspace.
// A leading slash means the workspace root, not the machine's. os.Root does
// the real enforcement; this only normalises the spelling.
func cleanPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimLeft(p, "/")
	if p == "" {
		return "."
	}
	return path.Clean(p)
}

// scriptPath is cleanPath for a path a script wants to use, and refuses the
// names that igor keeps for itself.
func scriptPath(op, p string) (string, error) {
	clean := cleanPath(p)
	for _, name := range strings.Split(clean, "/") {
		if isSaving(name) {
			return "", fmt.Errorf("%s %q: names that begin with %s are reserved for igor", op, p, savingPrefix)
		}
	}
	return clean, nil
}

// fileError hides the host's absolute paths from scripts and the model.
func fileError(op, p string, err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return fmt.Errorf("%s %q: %w", op, p, err)
}

// ReadFile reads a workspace file, refusing ones over the size limit.
func (s *Sandbox) ReadFile(p string) (string, error) {
	clean, err := scriptPath("read", p)
	if err != nil {
		return "", err
	}
	f, err := s.root.Open(clean)
	if err != nil {
		return "", fileError("read", p, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", fileError("read", p, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("read %q: is a directory", p)
	}
	if info.Size() > s.maxFileBytes {
		return "", fmt.Errorf("read %q: file is %d bytes, over the %d byte limit", p, info.Size(), s.maxFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, s.maxFileBytes+1))
	if err != nil {
		return "", fileError("read", p, err)
	}
	return string(data), nil
}

// WriteFile replaces a workspace file in one step, as file_write does.
func (s *Sandbox) WriteFile(p, content string) error { return s.writeFile(p, content, false) }

// RemoveFile deletes one file or one empty folder, as file_delete does.
func (s *Sandbox) RemoveFile(p string) error {
	clean, err := scriptPath("delete", p)
	if err != nil {
		return err
	}
	if entry, err := s.entry(clean); err == nil {
		s.changing(entry)
	}
	if err := s.root.Remove(clean); err != nil {
		return fileError("delete", p, err)
	}
	return nil
}

// ModTime is when a file was last changed. It returns false if there is no such
// file.
func (s *Sandbox) ModTime(p string) (time.Time, bool) {
	info, err := s.root.Stat(cleanPath(p))
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

// writeFile replaces a file, or adds to the end of it.
func (s *Sandbox) writeFile(p, content string, add bool) error {
	if int64(len(content)) > s.maxFileBytes {
		return fmt.Errorf("write %q: content is %d bytes, over the %d byte limit", p, len(content), s.maxFileBytes)
	}
	clean, err := scriptPath("write", p)
	if err != nil {
		return err
	}
	target, err := s.resolve(clean)
	if err != nil {
		return fileError("write", p, err)
	}
	if dir := path.Dir(target); dir != "." {
		if err := s.root.MkdirAll(dir, 0o755); err != nil {
			return fileError("write", p, err)
		}
	}
	s.changing(target)
	if add {
		err = s.appendFile(target, content)
	} else {
		err = s.replaceFile(target, content)
	}
	if err != nil {
		return fileError("write", p, err)
	}
	return nil
}

// appendFile adds to the file itself. Going through a copy, as replaceFile
// does, would lose what another program appended in the meantime, and two
// tasks adding lines to one log is an ordinary thing to do.
func (s *Sandbox) appendFile(target, content string) error {
	var f *os.File
	for range 5 {
		// macOS can answer that there is no such file when two programs create
		// it at the same moment. It is there when asked again.
		var err error
		if f, err = s.root.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if f == nil {
		return fs.ErrNotExist
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// replaceFile writes a new file beside the target and then renames it over the
// target, so that a reader, in this program or another, sees the old text or
// the new and never a part of it. target must have come from resolve: renaming
// over a symlink would replace the link and not the file it points to.
func (s *Sandbox) replaceFile(target, content string) (err error) {
	mode := fs.FileMode(0)
	switch info, err := s.root.Lstat(target); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case info.IsDir():
		return errors.New("is a directory")
	case !info.Mode().IsRegular():
		return errors.New("is not an ordinary file")
	default:
		// A rename does not ask whether the file itself may be written, so a
		// file the user has made read-only would lose its protection.
		f, err := s.root.OpenFile(target, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		f.Close()
		mode = info.Mode().Perm()
	}

	// The name cannot be guessed and the file must be new, so nothing can be
	// lying in wait under it.
	saving := path.Join(path.Dir(target), savingPrefix+rand.Text())
	f, err := s.root.OpenFile(saving, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			s.root.Remove(saving)
		}
	}()
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	if mode != 0 {
		if err := f.Chmod(mode); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return rename(s.root, saving, target)
}

var rename = (*os.Root).Rename // a variable so that a test can have it fail

var errEscapes = errors.New("path escapes from the workspace")

// resolve follows every symlink in a cleaned path and returns where it leads,
// which need not exist. os.Root still guards whatever is then done with the
// result, so a link changed in the meantime cannot lead outside.
func (s *Sandbox) resolve(clean string) (string, error) {
	at, todo := ".", strings.Split(clean, "/")
	for links := 0; len(todo) > 0; {
		name := todo[0]
		todo = todo[1:]
		if name == "" || name == "." {
			continue
		}
		if name == ".." {
			if at == "." {
				return "", errEscapes
			}
			at = path.Dir(at)
			continue
		}
		next := path.Join(at, name)
		info, err := s.root.Lstat(next)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			at = next
			continue
		}
		if links++; links > 40 {
			return "", errors.New("too many symlinks")
		}
		to, err := s.root.Readlink(next)
		if err != nil {
			return "", err
		}
		if path.IsAbs(to) {
			return "", errEscapes // as os.Root has it, wherever it points
		}
		todo = append(strings.Split(to, "/"), todo...)
	}
	return at, nil
}

// Protect keeps scripts from changing anything in a folder, or the folder
// itself. They can still read it. WriteFile is igor's own and is not affected. why ends
// the sentence that tells a script or model so, such as "with this model".
func (s *Sandbox) Protect(folder, why string) { s.protected, s.protectedWhy = folder, why }

// mayChange returns an error if a cleaned path is in the protected folder, under
// whatever name. In doubt it is: names that differ only in case are one folder
// on some systems.
func (s *Sandbox) mayChange(op, p, clean string) error {
	if s.protected == "" {
		return nil
	}
	folders := []string{s.protected}
	if real, err := s.resolve(s.protected); err == nil {
		folders = append(folders, real)
	}
	for _, find := range []func(string) (string, error){s.entry, s.resolve} {
		found, err := find(clean)
		if err != nil {
			continue // the operation itself reports it
		}
		for _, folder := range folders {
			if n := len(folder); strings.EqualFold(found, folder) || len(found) > n && found[n] == '/' && strings.EqualFold(found[:n], folder) {
				return fmt.Errorf("%s %q: nothing in %s may be changed %s. Use the plugins there are, or tell the user what is missing", op, p, s.protected, s.protectedWhy)
			}
		}
	}
	return nil
}

// OnChange has f called with the path of every file that a script is about to
// write or delete, before it does. The path is only for giving to Same.
func (s *Sandbox) OnChange(f func(changed string)) { s.onChange = f }

func (s *Sandbox) changing(resolved string) {
	if s.onChange != nil {
		s.onChange(resolved)
	}
}

// entry is where the name p itself is, with only the links to its folder
// followed. If p is a symlink, that is the link and not what it points to.
func (s *Sandbox) entry(clean string) (string, error) {
	dir, err := s.resolve(path.Dir(clean))
	return path.Join(dir, path.Base(clean)), err
}

// Same reports whether a path given to an OnChange function is that of file p,
// under whatever name either was reached. In doubt it says yes: names that
// differ only in case are one file on some systems.
func (s *Sandbox) Same(changed, p string) bool {
	clean := cleanPath(p)
	for _, find := range []func(string) (string, error){s.entry, s.resolve} {
		if found, err := find(clean); err == nil && strings.EqualFold(found, changed) {
			return true
		}
	}
	a, errA := s.root.Stat(changed)
	b, errB := s.root.Stat(clean)
	return errA == nil && errB == nil && os.SameFile(a, b)
}

// List returns the names in a workspace directory, sorted, with a trailing
// slash on sub-directories.
func (s *Sandbox) List(p string) ([]string, error) {
	clean, err := scriptPath("list", p)
	if err != nil {
		return nil, err
	}
	f, err := s.root.Open(clean)
	if err != nil {
		return nil, fileError("list", p, err)
	}
	defer f.Close()

	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, fileError("list", p, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if isSaving(name) {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > abandonedAfter {
				s.root.Remove(path.Join(clean, name))
			}
			continue
		}
		if e.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func (s *Sandbox) registerFiles(r Registrar) {
	// file_read(path) -> contents
	r.RegisterFunc("file_read", func(args ...any) (any, error) {
		if err := wantArgs("file_read", args, 1, 1); err != nil {
			return nil, err
		}
		p, err := wantString("file_read", args[0])
		if err != nil {
			return nil, err
		}
		return s.ReadFile(p)
	})

	write := func(name string, add bool) func(args ...any) (any, error) {
		return func(args ...any) (any, error) {
			if err := wantArgs(name, args, 2, 2); err != nil {
				return nil, err
			}
			p, err := wantString(name, args[0])
			if err != nil {
				return nil, err
			}
			content, err := wantString(name, args[1])
			if err != nil {
				return nil, err
			}
			clean, err := scriptPath("write", p)
			if err != nil {
				return nil, err
			}
			if err := s.mayChange("write", p, clean); err != nil {
				return nil, err
			}
			if err := s.mayWrite(name, p, content); err != nil {
				return nil, err
			}
			return true, s.writeFile(p, content, add)
		}
	}
	// file_write(path, content) replaces the file, creating folders as needed.
	r.RegisterFunc("file_write", write("file_write", false))
	// file_append(path, content) adds to the end of the file.
	r.RegisterFunc("file_append", write("file_append", true))

	// file_exists(path) -> true or false
	r.RegisterFunc("file_exists", func(args ...any) (any, error) {
		if err := wantArgs("file_exists", args, 1, 1); err != nil {
			return nil, err
		}
		p, err := wantString("file_exists", args[0])
		if err != nil {
			return nil, err
		}
		clean, err := scriptPath("file_exists", p)
		if err != nil {
			return false, nil
		}
		_, err = s.root.Stat(clean)
		return err == nil, nil
	})

	// file_list(path) -> array of names; folders end in "/"
	r.RegisterFunc("file_list", func(args ...any) (any, error) {
		if err := wantArgs("file_list", args, 0, 1); err != nil {
			return nil, err
		}
		p := "."
		if len(args) == 1 {
			var err error
			if p, err = wantString("file_list", args[0]); err != nil {
				return nil, err
			}
		}
		names, err := s.List(p)
		if err != nil {
			return nil, err
		}
		out := make([]any, len(names))
		for i, n := range names {
			out[i] = n
		}
		return out, nil
	})

	// file_delete(path) removes one file or one empty folder.
	r.RegisterFunc("file_delete", func(args ...any) (any, error) {
		if err := wantArgs("file_delete", args, 1, 1); err != nil {
			return nil, err
		}
		p, err := wantString("file_delete", args[0])
		if err != nil {
			return nil, err
		}
		clean, err := scriptPath("delete", p)
		if err != nil {
			return nil, err
		}
		if clean == "." {
			return nil, errors.New("file_delete: refusing to delete the workspace itself")
		}
		if err := s.mayChange("delete", p, clean); err != nil {
			return nil, err
		}
		if err := s.RemoveFile(p); err != nil {
			return nil, err
		}
		return true, nil
	})

	// dir_create(path) creates a folder and any missing parents.
	r.RegisterFunc("dir_create", func(args ...any) (any, error) {
		if err := wantArgs("dir_create", args, 1, 1); err != nil {
			return nil, err
		}
		p, err := wantString("dir_create", args[0])
		if err != nil {
			return nil, err
		}
		clean, err := scriptPath("create folder", p)
		if err != nil {
			return nil, err
		}
		if err := s.mayChange("create folder", p, clean); err != nil {
			return nil, err
		}
		if err := s.mayWrite("dir_create", p, ""); err != nil {
			return nil, err
		}
		if err := s.root.MkdirAll(clean, 0o755); err != nil {
			return nil, fileError("create folder", p, err)
		}
		return true, nil
	})
}
