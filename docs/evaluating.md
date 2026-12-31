---
title: Measuring reliability
nav_order: 11
description: Compare models and settings with igor-eval.
---

# Measuring reliability

A model's output varies from run to run, so one good or bad run proves
little. `igor-eval` runs a set of tasks several times each and reports how
often igor got them right and how much trouble it had on the way.

```bash
bin/igor-eval -runs 5
```

| Flag | Meaning |
|---|---|
| `-runs N` | Times to run each task (default 3) |
| `-task a,b` | Run only the named tasks |
| `-tasks path` | Task file (default `eval/tasks.json`) |
| `-fixtures path` | Folder copied into every run's workspace (default `eval/fixtures`) |
| `-timeout 10m` | Limit for one run |
| `-mode full` or `-mode index` | How the model is told about plugins, in place of `plugin_mode` in the config |
| `-seed path` | Folder of plugins to put in every run's workspace, such as `eval/plugins`, as if they had been written in earlier sessions |
| `-without a,b` | Hide the named built-in tools, to measure what their presence in the tool list costs. Instructions about `query_csv` go with it. |
| `-out path` | Where results go (default `eval-results/<time>`) |
| `-profile name` | Model profile to measure, in place of the one the config names |
| `-unload` | Before the first task, have the server unload every model it has loaded. See [Comparing profiles](#comparing-profiles). |
| `-config path` | Config file; the model, http, limits, `plugin_mode` and `disabled_tools` settings are used, and `commands` is ignored. Point it at different files to compare settings. |

The `Makefile` runs the shipped sets of tasks from source, without building first:

| Command | Tasks |
|---|---|
| `make eval` | The ten standard tasks |
| `make eval-writing` | Tasks that need a plugin written |
| `make eval-plugins` | Tasks about existing plugins, in full mode and then index mode, or only in `MODE` |
| `make eval-profiles PROFILES="a b"` | One set for each model profile in turn: `SUITE=standard` (the default), `writing` or `plugins` |

`PROFILE`, `RUNS`, `TASK`, `MODE`, `WITHOUT` and `OUT` set the flags of the same
names, `UNLOAD=yes` adds `-unload`, and `ARGS` adds any others:

```bash
make eval PROFILE=qwen4 RUNS=5 TASK=team_plan_count,top_country
```

With `eval-profiles`, each profile's results go in a folder of its own inside `OUT`,
and `-unload` is on unless you give `UNLOAD=no`.

Every run gets a fresh workspace, so runs cannot affect each other or your
own workspace. Ctrl-C stops after the current run and reports what finished.

The report has one row per task:

- **Correct**: the final answer matched the expected values.
- **Clean**: correct, with no plugin load failures or warnings on the way.
- **No answer**: the turn ended in an error such as the step limit or a timeout.
- **Plugin writes, load failures, warnings**: totals across the task's runs.

A second table shows how plugins were used:

- **First prompt**: the average size in tokens of a run's first request, as the
  server counted it: instructions, tool list and question. `-` if the server does
  not say.
- **Failed calls**: tool calls of any kind that returned an error.
- **run_plugin, describe_plugin**: calls to those tools.

With `-seed` it also has these, about the plugins that were there at the start:

- **Used existing**: runs that got a result from every plugin the task is about,
  or from any plugin if the task names none. A plugin the model has rewritten no
  longer counts.
- **Wrote one**: runs that wrote a plugin of their own.
- **Looked up first**: runs that called `describe_plugin` on a plugin before using it.
- **Existing calls, failed**: calls to those plugins, directly or through
  `run_plugin`, and how many returned an error.

Below the tables it lists the plugin load errors seen, most common first,
which shows what syntax the model gets wrong, and the folder of every run
that failed. Each run folder holds that run's session log and workspace,
including the plugins the model wrote. `results.json` has the raw numbers, and
`settings.json` the profile and all the settings the runs were made with.

A task is a name, a prompt, and regular expressions that must all match the
final answer (case-insensitive):

```json
{
  "name": "team_plan_count",
  "prompt": "Look at data/users.csv. How many users are on the \"team\" plan?",
  "expect": ["\\b50\\b"]
}
```

Put `\b` around numbers so that 50 does not match 500. A pattern does not have to
allow for Markdown: it may match the answer as written, or the answer without
backslash escapes (`keen\_lynx53`), without pairs of emphasis and code markers
(`_50_`), and with special spaces and hyphens, such as no-break ones, made
ordinary. Markers between two letters or digits stay, so `2*5*3` does not become
253. Numbers are not touched otherwise: a pattern has to allow for a thousands
separator itself, as in `4,?160`. `results.json`, the report and the session log
keep the answer as the model wrote it. The check is on the
text of the answer only, so a model that guesses the right number passes.

A task about existing plugins also names them, as `"uses": ["account_health"]`,
and is refused unless `-seed` supplies them.

If the profile has a `reasoning_effort` that its model does not accept, a warning says so
at the start and again below the report. See
[Thinking levels](model-profiles.md#thinking-levels).

## Comparing profiles

Ollama keeps a model in memory for a while after its last request. The next model you
measure may then not fit on the GPU beside it, and run several times slower than it
would alone. With `-unload`, `igor-eval` first asks the server to unload everything it has
loaded, and prints what that was. `make eval-profiles` does this before each profile
(with `SUITE=plugins`, before each mode):

```bash
make eval-profiles PROFILES="qwen4 gemma4"
```

**On a server you share, this unloads other people's models too**, and those of your own
chats and of `igor-server`. Nobody loses an answer: a model that is busy finishes it first.
But their next message has to wait for the model to load again, and loads it beside the one
you are measuring. That is why no other command unloads anything unless you ask for it. To
compare profiles without it:

```bash
make eval-profiles PROFILES="qwen4 gemma4" UNLOAD=no
```

`igor-eval` waits up to 30 seconds until the server has nothing loaded. If something is still
there after that, it says what, and carries on: be careful with the times of that run. The
first task of a run includes the time to load the model, for every profile alike.

This works only with Ollama, through either `api`. igor takes `base_url` without the `/v1` at
its end as the address of the server, and asks it for its list of loaded models. If the
address does not end in `/v1` with `"api": "openai"`, or the answer is not such a list, igor
says that nothing was unloaded and carries on.

## Tasks that need a plugin written

The ten standard tasks are mostly answered with `query_csv`, so they say little
about how well a model writes plugins. `eval/writing-tasks.json` has fourteen
tasks that the built-in tools cannot answer: a median, a standard deviation,
arithmetic across columns, parsing a log file and a nested JSON file, repairing
a plugin that is already there, and making a tool that takes an argument. Their
files are in `eval/writing-fixtures`, which are too large to read in one tool
result.

```bash
bin/igor-eval -tasks eval/writing-tasks.json -fixtures eval/writing-fixtures
```

Runs take three to four times as long as the standard tasks. In the report,
PLUGIN WRITES and LOAD FAILURES show how much rewriting an answer took.

## Comparing the plugin modes

`eval/plugins` holds 33 plugins of the kind igor writes. The tasks in
`eval/plugin-tasks.json` ask for things that only those plugins define, such as
an account's health score, so the answer comes from calling the right one with
the right arguments. The rules are only in the plugins' code: `query_csv`, which
the model otherwise prefers for CSV files, cannot answer them. The ten tasks in `eval/tasks.json` need none of them, and
show what having them around costs.

The tasks about the plugins, in each mode:

```bash
bin/igor-eval -mode full -seed eval/plugins -tasks eval/plugin-tasks.json -runs 5 -out eval-results/plugins-full
```

```bash
bin/igor-eval -mode index -seed eval/plugins -tasks eval/plugin-tasks.json -runs 5 -out eval-results/plugins-index
```

The usual ten, with the same plugins in the workspace:

```bash
bin/igor-eval -mode full -seed eval/plugins -runs 5 -out eval-results/tasks-full
```

```bash
bin/igor-eval -mode index -seed eval/plugins -runs 5 -out eval-results/tasks-index
```

A run that got round the plugins shows up under Used existing. To see whether
`query_csv` is what draws the model away, add `-without query_csv` to both modes
as a further pair of runs; it is not the main comparison, because a real chat has
that tool.

Run them one after another with nothing else using the model server, and use a
new `-out` folder each time. Compare Correct, Failed calls and Existing calls
with their failures for reliability, and First prompt and Avg time for cost. Each
run is a single turn in a new conversation, so what index mode saves in a long
chat, where a new plugin no longer makes the server read everything again, does
not show here.
