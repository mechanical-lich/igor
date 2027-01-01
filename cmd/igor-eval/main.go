// Command igor-eval runs a set of tasks against the configured model several
// times each and reports how often igor got them right.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/eval"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/safetext"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "igor-eval:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "igor.json", "config file; the model, http, limits, plugin_mode and disabled_tools settings are used")
	tasksPath := flag.String("tasks", "eval/tasks.json", "task definitions")
	fixtures := flag.String("fixtures", "eval/fixtures", "folder copied into each run's workspace")
	out := flag.String("out", "", "folder for results (default eval-results/<time>)")
	runs := flag.Int("runs", 3, "times to run each task")
	only := flag.String("task", "", "comma-separated task names to run (default all)")
	timeout := flag.Duration("timeout", 10*time.Minute, "limit for a single run")
	without := flag.String("without", "", "comma-separated built-in tools to hide, to measure what their presence costs")
	mode := flag.String("mode", "", "how the model is told about workspace plugins, full or index (default: plugin_mode in the config)")
	seed := flag.String("seed", "", "folder of plugins to put in each run's workspace, such as eval/plugins (default none)")
	profile := flag.String("profile", "", "model profile to measure (default: the one the config names)")
	unload := flag.Bool("unload", false, "first have the server unload every model it has loaded, including any that others are using (Ollama only)")
	flag.Parse()

	cfg, _, err := config.LoadProfile(*configPath, *profile)
	if err != nil {
		return err
	}
	switch *mode {
	case "":
	case config.PluginsFull, config.PluginsIndex:
		cfg.PluginMode = *mode
	default:
		return fmt.Errorf("-mode must be %s or %s, not %q", config.PluginsFull, config.PluginsIndex, *mode)
	}
	tasks, err := eval.LoadTasks(*tasksPath)
	if err != nil {
		return err
	}
	if *only != "" {
		tasks, err = filter(tasks, strings.Split(*only, ","))
		if err != nil {
			return err
		}
	}

	outDir := *out
	if outDir == "" {
		outDir = filepath.Join("eval-results", time.Now().Format("20060102-150405"))
	}
	if outDir, err = filepath.Abs(outDir); err != nil {
		return err
	}

	effort := cfg.Model.ReasoningEffort
	if effort == "" {
		effort = "model default"
	}
	fmt.Fprintf(os.Stderr, "Using %s, reasoning effort: %s, tool output limit: %d\n",
		cfg.Using(), effort, cfg.Limits.MaxToolOutput)
	if len(cfg.Model.ExtraBody) > 0 {
		// It can hold the reasoning effort too, in a provider's own form.
		extra, _ := json.Marshal(cfg.Model.ExtraBody)
		fmt.Fprintf(os.Stderr, "Extra request fields: %s\n", extra)
	}
	thinking, err := llm.ThinkingWarning(context.Background(), cfg)
	if thinking != "" {
		fmt.Fprintln(os.Stderr, "Warning:", thinking)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Could not check the reasoning effort:", safetext.Clean(err.Error()))
	}
	if hidden := append(slices.Clone(cfg.DisabledTools), splitList(*without)...); len(hidden) > 0 {
		fmt.Fprintf(os.Stderr, "Hidden built-in tools: %s\n", strings.Join(hidden, ", "))
	}
	seeded := "no plugins seeded"
	if *seed != "" {
		seeded = "plugins seeded from " + *seed
	}
	fmt.Fprintf(os.Stderr, "Plugin mode: %s, %s\n", cfg.PluginMode, seeded)
	fmt.Fprintf(os.Stderr, "%d task(s) x %d run(s), results in %s\n", len(tasks), *runs, outDir)
	fmt.Fprintln(os.Stderr, "Ctrl-C stops after the current run and reports what finished.")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var before func(context.Context)
	if *unload {
		before = func(ctx context.Context) { unloadModels(ctx, os.Stderr, cfg.Model, unloadLimit) }
	}
	done, total := 0, len(tasks)**runs
	results, runErr := eval.Run(ctx, tasks, eval.Options{
		Config:      cfg,
		FixturesDir: *fixtures,
		PluginsDir:  *seed,
		OutDir:      outDir,
		Runs:        *runs,
		Timeout:     *timeout,
		Without:     splitList(*without),
		NewModel: func() llm.Client {
			return llm.FromConfig(cfg.Model, os.Getenv(cfg.Model.APIKeyEnv))
		},
		Before: before,
		Progress: func(r eval.Result) {
			done++
			status := "wrong"
			switch {
			case r.Passed:
				status = "ok"
			case r.Error != "":
				status = "no answer"
			}
			fmt.Fprintf(os.Stderr, "[%d/%d] %-22s run %d  %-9s %2d steps, %d plugin writes, %d load failures, %.0fs\n",
				done, total, r.Task, r.Run, status, r.Steps, r.PluginWrites, r.LoadFailures, r.Seconds)
		},
	})
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		return runErr
	}

	// A run interrupted by Ctrl-C is recorded as an error, but it says
	// nothing about the model, so leave it out of the report.
	if n := len(results); errors.Is(runErr, context.Canceled) && n > 0 && strings.Contains(results[n-1].Error, context.Canceled.Error()) {
		results = results[:len(results)-1]
	}

	if err := eval.SaveResults(outDir, results); err != nil {
		fmt.Fprintln(os.Stderr, "could not save results:", err)
	}
	report := eval.Report(results)
	if thinking != "" {
		report += "\nWarning: " + thinking + "\n"
	}
	if err := os.WriteFile(filepath.Join(outDir, "report.txt"), []byte(report), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "could not save report:", err)
	}
	fmt.Println()
	fmt.Print(report)
	return nil
}

// unloadLimit is how long to wait for the server to have nothing loaded.
const unloadLimit = 30 * time.Second

// unloadModels carries out -unload and says what came of it. The runs go on
// whatever that is.
func unloadModels(ctx context.Context, out io.Writer, m config.Model, limit time.Duration) {
	gone, left, err := llm.Unload(ctx, m, os.Getenv(m.APIKeyEnv), limit)
	if ctx.Err() != nil {
		return
	}
	if len(gone) > 0 {
		fmt.Fprintf(out, "Unloaded from %s: %s\n", m.Server(), modelNames(gone))
	}
	switch {
	case err != nil && len(gone) == 0:
		fmt.Fprintf(out, "Warning: nothing was unloaded from %s: %s\n", m.Server(), safetext.Clean(err.Error()))
	case err != nil:
		fmt.Fprintf(out, "Warning: not everything was unloaded: %s\n", safetext.Clean(err.Error()))
	case len(gone)+len(left) == 0:
		fmt.Fprintf(out, "Nothing to unload: %s has no models loaded.\n", m.Server())
	}
	if len(left) > 0 {
		fmt.Fprintf(out, "Warning: still loaded: %s. Something else may be using the server, and the times below may be too long.\n", modelNames(left))
	}
}

func modelNames(names []string) string { return safetext.Clean(strings.Join(names, ", ")) }

func splitList(s string) []string {
	var out []string
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func filter(tasks []eval.Task, names []string) ([]eval.Task, error) {
	var out []eval.Task
	for _, name := range names {
		name = strings.TrimSpace(name)
		found := false
		for _, t := range tasks {
			if t.Name == name {
				out = append(out, t)
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("no task named %q", name)
		}
	}
	return out, nil
}
