// Command igor is a small agent harness whose tools are BASIC plugins
// confined to one workspace folder.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/sessionlog"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "igor:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "igor.json", "path to the config file")
	prompt := flag.String("p", "", "run one prompt and exit instead of starting a chat")
	listTools := flag.Bool("tools", false, "list the available tools and exit")
	flag.Parse()

	cfg, found, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	sb, err := sandbox.New(cfg)
	if err != nil {
		return err
	}
	defer sb.Close()

	plugins, err := plugin.NewRegistry(sb, cfg.Limits)
	if err != nil {
		return err
	}
	plugins.Reload()

	if *listTools {
		for _, t := range plugins.Tools() {
			kind := "plugin"
			if t.Builtin {
				kind = "built-in"
			}
			fmt.Printf("%-16s %-9s %s\n", t.Name, kind, t.Description)
		}
		for file, msg := range plugins.Errors() {
			fmt.Fprintf(os.Stderr, "failed to load %s/%s: %s\n", plugin.Dir, file, msg)
		}
		for file, warnings := range plugins.NewWarnings() {
			for _, w := range warnings {
				fmt.Fprintf(os.Stderr, "warning in %s/%s: %s\n", plugin.Dir, file, w)
			}
		}
		return nil
	}

	model := llm.FromConfig(cfg.Model, os.Getenv(cfg.Model.APIKeyEnv))
	observer := agent.Observer{
		ToolCall: func(name, args string) {
			fmt.Fprintf(os.Stderr, "  -> %s %s\n", name, oneLine(args, 200))
		},
		Trimmed: func(summary string) {
			fmt.Fprintf(os.Stderr, "  (conversation trimmed to fit the model's memory, %s)\n", summary)
		},
		ToolResult: func(name, result string, failed bool) {
			mark := "<-"
			if failed {
				mark = "<- FAILED"
			}
			fmt.Fprintf(os.Stderr, "  %s %s\n", mark, oneLine(result, 200))
		},
	}
	ag := agent.New(model, plugins, cfg.Limits, observer)
	ag.SetContextTokens(cfg.Model.ContextTokens)

	logPath := ""
	if cfg.LogDir != "" {
		log, err := sessionlog.Create(cfg.LogDir)
		if err != nil {
			return err
		}
		defer log.Close()
		log.Record("session", map[string]any{"model": cfg.Model.Name, "base_url": cfg.Model.BaseURL, "workspace": cfg.Workspace})
		ag.SetRecorder(log)
		logPath = log.Path()
	}

	if *prompt != "" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		answer, err := ag.Send(ctx, *prompt)
		if err != nil {
			return err
		}
		fmt.Println(answer)
		return nil
	}

	if !found {
		fmt.Fprintf(os.Stderr, "No %s found; using defaults.\n", *configPath)
	}
	fmt.Fprintf(os.Stderr, "igor: model %s at %s, workspace %s\n", cfg.Model.Name, cfg.Model.BaseURL, cfg.Workspace)
	if logPath != "" {
		fmt.Fprintln(os.Stderr, "Session log:", logPath)
	}
	fmt.Fprintln(os.Stderr, "Type a message. Ctrl-C stops the current turn; Ctrl-D quits.")

	input := bufio.NewScanner(os.Stdin)
	input.Buffer(make([]byte, 64*1024), 1<<20)
	for {
		fmt.Fprint(os.Stderr, "\n> ")
		if !input.Scan() {
			fmt.Fprintln(os.Stderr)
			return input.Err()
		}
		line := strings.TrimSpace(input.Text())
		if line == "" {
			continue
		}

		// Ctrl-C cancels this turn only, then the chat carries on.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		answer, err := ag.Send(ctx, line)
		stop()
		switch {
		case errors.Is(err, context.Canceled):
			fmt.Fprintln(os.Stderr, "(stopped)")
		case err != nil:
			fmt.Fprintln(os.Stderr, "error:", err)
		default:
			fmt.Println(answer)
		}
	}
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}
