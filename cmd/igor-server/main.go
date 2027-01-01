// Command igor-server runs igor's schedules and background tasks while nobody
// is at the prompt. It takes its work from the tasks folder in igor's home,
// where the interactive igor puts it.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/secrets"
	"github.com/mechanical-lich/igor/internal/server"
	"github.com/mechanical-lich/igor/internal/tasks"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "igor-server:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "igor.json", "path to the config file")
	profile := flag.String("profile", "", "model profile for prompt tasks that have none of their own (default: the one the config names)")
	flag.Parse()
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flag.Arg(0))
	}

	cfg, found, err := config.LoadProfile(*configPath, *profile)
	if err != nil {
		return err
	}
	if err := cfg.OpenCommands(); err != nil {
		return err
	}
	kept := secrets.Open(cfg.SecretsPath(), cfg.Workspace, cfg.HTTP.AllowPrivate)
	if err := kept.Err(); err != nil {
		return err
	}
	lock, err := server.Lock(&cfg)
	if err != nil {
		return err
	}
	defer lock.Release()

	say := func(line string) {
		fmt.Printf("%s  %s\n", time.Now().Format("2006-01-02 15:04:05"), line)
	}
	if !found {
		say(fmt.Sprintf("no %s found; using defaults", *configPath))
	}
	for _, warning := range append(kept.Warnings(), cfg.CommandWarnings()...) {
		say("warning: " + warning)
	}
	if all := cfg.Commands.List(); len(all) > 0 {
		names := make([]string, len(all))
		for i, c := range all {
			names[i] = c.Name
		}
		say("commands in the config: " + strings.Join(names, ", "))
	}
	store := tasks.Open(cfg.TaskDir())
	if len(cfg.Destinations) > 0 {
		names := make([]string, len(cfg.Destinations))
		for i, d := range cfg.Destinations {
			names[i] = d.Name
		}
		say("destinations in the config: " + strings.Join(names, ", ") + ". Restart igor-server when you change them")
		for _, warning := range agent.DestinationWarnings(cfg, store) {
			say("warning: " + tasks.OneLine(warning, 1000))
		}
	}
	if len(cfg.RoleNames()) > 1 || cfg.ReplacesDefault() {
		say("roles: " + strings.Join(cfg.RoleNames(), ", ") + ". Restart igor-server when you change them in the config")
		for _, warning := range agent.RoleWarnings(cfg) {
			say("warning: " + tasks.OneLine(warning, 1000))
		}
	}
	if len(cfg.Threads) > 0 {
		say("threads in the config: " + strings.Join(cfg.Threads.Names(), ", ") + ". Restart igor-server when you change them")
		for _, warning := range agent.ThreadWarnings(cfg, store) {
			say("warning: " + tasks.OneLine(warning, 1000))
		}
	}
	schedules := 0
	for _, sch := range store.Schedules() {
		if sch.Thread == "" {
			schedules++
		}
	}
	say(fmt.Sprintf("igor-server started: home %s, %d schedules, %d tasks waiting. Ctrl-C stops it.",
		cfg.Home, schedules, len(store.Unfinished())))

	if cfg.Profile == "" {
		say("prompt tasks use " + cfg.Using())
	} else {
		say("each prompt task uses its own model profile; one that has none gets " + cfg.Using())
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Beside the work, which must not wait for a model server. A prompt task can
	// be on any profile, so all of them count.
	go llm.ThinkingWarnings(ctx, cfg, func(_, warning string, _ error) {
		if warning != "" {
			say("warning: " + warning)
		}
	})
	told := make(chan struct{})
	go func() {
		defer close(told)
		<-ctx.Done()
		// Back to the normal handling, so a second Ctrl-C ends the program
		// at once if whatever is running will not stop.
		stop()
		say("stopping; a plugin that is running will finish first, which can take minutes, and a prompt task is interrupted (Ctrl-C again to quit at once)")
	}()

	server.New(cfg, store, func(cfg config.Config) llm.Client {
		return llm.FromConfig(cfg.Model, os.Getenv(cfg.Model.APIKeyEnv))
	}, say).Run(ctx)
	<-told
	say("igor-server stopped")
	return nil
}
