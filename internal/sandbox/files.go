package sandbox

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
)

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

// fileError hides the host's absolute paths from scripts and the model.
func fileError(op, p string, err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return fmt.Errorf("%s %q: %v", op, p, err)
}

// ReadFile reads a workspace file, refusing ones over the size limit.
func (s *Sandbox) ReadFile(p string) (string, error) {
	f, err := s.root.Open(cleanPath(p))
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

func (s *Sandbox) writeFile(p, content string, flag int) error {
	if int64(len(content)) > s.maxFileBytes {
		return fmt.Errorf("write %q: content is %d bytes, over the %d byte limit", p, len(content), s.maxFileBytes)
	}
	clean := cleanPath(p)
	if dir := path.Dir(clean); dir != "." {
		if err := s.root.MkdirAll(dir, 0o755); err != nil {
			return fileError("write", p, err)
		}
	}
	f, err := s.root.OpenFile(clean, os.O_WRONLY|os.O_CREATE|flag, 0o644)
	if err != nil {
		return fileError("write", p, err)
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return fileError("write", p, err)
	}
	return f.Close()
}

// List returns the names in a workspace directory, sorted, with a trailing
// slash on sub-directories.
func (s *Sandbox) List(p string) ([]string, error) {
	f, err := s.root.Open(cleanPath(p))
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

	write := func(name string, flag int) func(args ...any) (any, error) {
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
			return true, s.writeFile(p, content, flag)
		}
	}
	// file_write(path, content) replaces the file, creating folders as needed.
	r.RegisterFunc("file_write", write("file_write", os.O_TRUNC))
	// file_append(path, content) adds to the end of the file.
	r.RegisterFunc("file_append", write("file_append", os.O_APPEND))

	// file_exists(path) -> true or false
	r.RegisterFunc("file_exists", func(args ...any) (any, error) {
		if err := wantArgs("file_exists", args, 1, 1); err != nil {
			return nil, err
		}
		p, err := wantString("file_exists", args[0])
		if err != nil {
			return nil, err
		}
		_, err = s.root.Stat(cleanPath(p))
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
		clean := cleanPath(p)
		if clean == "." {
			return nil, errors.New("file_delete: refusing to delete the workspace itself")
		}
		if err := s.root.Remove(clean); err != nil {
			return nil, fileError("delete", p, err)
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
		if err := s.root.MkdirAll(cleanPath(p), 0o755); err != nil {
			return nil, fileError("create folder", p, err)
		}
		return true, nil
	})
}
