package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/x/term"
	"github.com/mechanical-lich/igor/internal/app"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/safetext"
	"github.com/mechanical-lich/igor/internal/shelf"
)

// The flags about plugins and libraries that others wrote.

type shelfFlags struct {
	index, check, installed, update, sources *bool
	install, uninstall                       *string
	addSource, removeSource                  *string
	replace, yes, withLibraries              *bool

	words []string // what was given besides flags
}

func defineShelfFlags() *shelfFlags {
	return &shelfFlags{
		index:         flag.Bool("index", false, "write the list of a repository of plugins from its folders and exit; give the folder after it, or leave it out for the current one"),
		check:         flag.Bool("check", false, "with -index: change nothing, and fail if the list does not fit the files"),
		install:       flag.String("install", "", "install a plugin or library and exit: a name, <source>/<name>, an https address or a folder that begins with ./ or /"),
		installed:     flag.Bool("installed", false, "list what was installed, and what has been changed since, and exit"),
		update:        flag.Bool("update", false, "list what there is a newer version of and exit; with a name after it, show what is different and update that"),
		uninstall:     flag.String("uninstall", "", "remove the installed plugin or library with this name and exit"),
		sources:       flag.Bool("sources", false, "read the lists of all sources, show what they have and exit"),
		addSource:     flag.String("add-source", "", "add a source with this name to the config and exit; give its address after it"),
		removeSource:  flag.String("remove-source", "", "take the source with this name out of the config and exit"),
		replace:       flag.Bool("replace", false, "with -install: replace what is in the workspace, after showing what is different"),
		yes:           flag.Bool("yes", false, "with -install, -update and -uninstall: do not ask. Not for third-party sources on the network"),
		withLibraries: flag.Bool("with-libraries", false, "with -uninstall: also remove the libraries that nothing else needs"),
	}
}

// chosen reports whether one of them was given that does something.
func (f *shelfFlags) chosen() (n int) {
	for _, on := range []bool{*f.index, *f.installed, *f.update, *f.sources, *f.install != "", *f.uninstall != "", *f.addSource != "", *f.removeSource != ""} {
		if on {
			n++
		}
	}
	return n
}

// parse reads flags that come after a word too, as in: igor -update discord -yes. Go
// stops at the first word.
func (f *shelfFlags) parse() error {
	if f.chosen() == 0 {
		if *f.check || *f.replace || *f.yes || *f.withLibraries {
			return errors.New("-check goes with -index, -replace with -install, -yes with -install, -update and -uninstall, and -with-libraries with -uninstall")
		}
		return nil
	}
	for rest := flag.Args(); len(rest) > 0; rest = flag.Args() {
		f.words = append(f.words, rest[0])
		if err := flag.CommandLine.Parse(rest[1:]); err != nil {
			return err
		}
	}
	if f.chosen() > 1 {
		return errors.New("give -index, -install, -installed, -update, -uninstall, -sources, -add-source and -remove-source one at a time")
	}
	most := 0
	switch {
	case *f.index, *f.update, *f.install != "", *f.addSource != "":
		most = 1
	}
	if len(f.words) > most {
		return fmt.Errorf("there is a word too many: %s", f.words[most])
	}
	if *f.addSource != "" && len(f.words) == 0 {
		return errors.New("-add-source needs a name and an address: igor -add-source friends https://github.com/someone/their-plugins")
	}
	return nil
}

func (f *shelfFlags) word() string {
	if len(f.words) == 0 {
		return ""
	}
	return f.words[0]
}

// beforeOpening carries out those that need no workspace. done is false for the others.
func (f *shelfFlags) beforeOpening(configPath string) (done bool, err error) {
	switch {
	case *f.index:
		folder := f.word()
		if folder == "" {
			folder = "."
		}
		said, warnings, err := shelf.WriteIndex(folder, *f.check)
		for _, w := range warnings {
			fmt.Fprintln(os.Stderr, "warning:", oneLine(w, 2000))
		}
		if err != nil && *f.check {
			return true, errors.New(safetext.Clean(err.Error()))
		}
		if err != nil {
			return true, fmt.Errorf("the list was not written:\n%s", safetext.Clean(err.Error()))
		}
		return true, say(said, nil)
	case *f.removeSource != "":
		if err := config.RemoveSource(configPath, *f.removeSource); err != nil {
			return true, err
		}
		return true, say(fmt.Sprintf("Removed the source %s from %s. What was installed from it stays.", *f.removeSource, configPath), nil)
	case *f.addSource != "":
		return true, addSource(configPath, *f.addSource, f.word())
	}
	return false, nil
}

func addSource(configPath, name, address string) error {
	if !config.IsAddress(address) {
		return fmt.Errorf("%q is not an address. Give one that begins with https://, or a folder that begins with ./ or /", address)
	}
	if !strings.Contains(address, "://") && !strings.HasPrefix(address, "~") {
		// It was meant from here, and the config would take it from its own folder.
		full, err := filepath.Abs(address)
		if err != nil {
			return err
		}
		address = full
	}
	if err := config.AddSource(configPath, name, address); err != nil {
		return err
	}
	fmt.Printf("Added the source %s to %s. It is a third-party source: whoever owns it decides what is in it.\n\n", name, configPath)
	a, err := app.Open(configPath)
	if err != nil {
		return err
	}
	fmt.Print(a.Sources(context.Background()))
	return nil
}

// carryOut does the rest.
func (f *shelfFlags) carryOut(a *app.App) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	switch {
	case *f.installed:
		return show(a.Installed())
	case *f.sources:
		return show(a.Sources(ctx), nil)
	case *f.update && f.word() == "":
		return show(a.Updates(ctx))
	}

	// Without a terminal the answer would come from whatever is piped in, which is not a
	// person who has read the question.
	if hasTerminal() {
		a.SetApprover(&askOnTerminal{readLines(os.Stdin), os.Stderr})
	}
	opts := app.InstallOptions{Replace: *f.replace, Yes: *f.yes, WithLibraries: *f.withLibraries}
	var said string
	var err error
	switch {
	case *f.update:
		said, err = a.Update(ctx, f.word(), opts)
	case *f.uninstall != "":
		said, err = a.Uninstall(ctx, *f.uninstall, opts)
	default:
		opts.Name = f.word()
		said, err = a.Install(ctx, *f.install, opts)
	}
	if errors.Is(err, app.ErrNobodyToAsk) {
		return errors.New("this needs your approval, and there is no terminal to ask on. For the official source and for a folder on this computer, -yes goes ahead without asking")
	}
	if err != nil {
		return errors.New(safetext.Clean(err.Error()))
	}
	return say(safetext.Clean(said), nil)
}

func show(text string, err error) error {
	if err != nil {
		return err
	}
	fmt.Print(safetext.Clean(text))
	return nil
}

// hasTerminal is a variable for the tests, which have none.
var hasTerminal = func() bool { return term.IsTerminal(os.Stdin.Fd()) }
