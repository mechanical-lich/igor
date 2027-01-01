---
title: Working on igor
nav_order: 12
description: Build targets, project layout and tests.
---

# Working on igor

## Make targets

The `Makefile` has shortcuts for working on igor. `make` lists them all:

| Command | What it does |
|---|---|
| `make run`, `make server` | Run igor or igor-server from source. Add flags with `ARGS`, as in `make run ARGS="-resume"`. |
| `make build` | Build igor, igor-server and igor-eval for this computer into `bin/` |
| `make dist` | Build igor and igor-server for macOS and Linux into `dist/`, a folder for each platform. `make dist-linux-arm64` builds just one. |
| `make check` | Check formatting, run `go vet` and run the tests |
| `make race` | Run the tests with the race detector, which takes about three times as long. Worth doing after changing `igor-server` |
| `make eval` | Measure reliability. See [Measuring reliability](evaluating.md). |
| `make clean` | Remove `bin/` and `dist/` |

To work on igor and Mechanical Basic together, uncomment the `replace` line
in `go.mod`, which points at a checkout of that repository beside this one.

## Project layout

| Path | Purpose |
|---|---|
| `cmd/igor` | Command-line entry point, the line-by-line chat and the flags |
| `cmd/igor-server` | Runs background tasks and schedules |
| `cmd/igor-eval` | Reliability measurement command |
| `internal/eval` | Task loading, run loop, metrics and report |
| `eval/` | The shipped tasks, their fixture data, and a set of plugins to seed runs with |
| `internal/app` | igor without a face: what both kinds of chat and the flags are built on |
| `internal/tui` | The screen, built with [Bubble Tea](https://github.com/charmbracelet/bubbletea) |
| `internal/agent` | The core loop and the system prompt |
| `internal/llm` | Chat model client, with and without streaming |
| `internal/plugin` | Plugin loading and execution; built-in plugins in `builtin/` |
| `internal/svgpng` | SVG to PNG conversion |
| `internal/sandbox` | File and HTTP functions exposed to plugins |
| `internal/secrets` | The secrets file, and finding secrets in text |
| `internal/commands` | The commands in the config: checking them and their parameters, and running them |
| `internal/paths` | Whether a file is in a folder |
| `internal/pluginlog` | What plugins log |
| `internal/sessionlog` | Session log writer |
| `internal/chat` | Saved conversations |
| `internal/notes` | The notes file and its limits |
| `internal/tasks` | The files that hold tasks and schedules |
| `internal/server` | The loop that runs them |
| `internal/review` | Shows how a plugin differs from the version that was approved |
| `internal/shelf` | Repositories of plugins: their list, and installing, updating and removing |
| `internal/filelock` | File locks shared by igor and igor-server |
| `internal/safetext` | Makes text from files, the web and the model safe to show in a terminal |
| `internal/config` | Config loading and defaults |

## Tests

```bash
go test ./...
```

The tests use a scripted stand-in for the model, so they need no network.

One test, `TestIgorIsToldWhatItAlwaysWas`, compares the instructions and tools that the model
gets as `igor`, in several hundred combinations of settings, with those on record in
`internal/app/testdata`. If you change the wording on purpose, measure the effect with
`make eval` first. Then put the new text on record:

```bash
go test ./internal/app -run TestIgorIsToldWhatItAlwaysWas -update-golden
```
