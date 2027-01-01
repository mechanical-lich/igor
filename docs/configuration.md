---
title: Configuration
nav_order: 5
description: Every setting in igor.json and its default.
---

# Configuration

igor reads `igor.json` in the current folder, or the file given with `-config`.
All settings are optional; anything left out uses the default shown. Relative
paths are resolved from the folder containing the config file.

## The home folder

Everything igor creates goes in one folder, its home, which is `igor-home`
beside the config file unless you change it:

| In the home folder | Contents |
|---|---|
| `workspace/` | The files plugins can read and write, including `plugins/` |
| `chats/` | Saved conversations |
| `conversations/` | Conversations with people who [write to igor](answering-messages.md#memory) through a thread |
| `logs/` | Session logs, and in `logs/plugins/` what plugins log |
| `secrets.json` | Keys that plugins may use, if you make this file. See [Secrets](secrets.md). |
| `sources/` | What was [installed](installing.md) from where, and the lists of the sources |
| `roles/` | A good place for the [instructions of your roles](roles.md#defining-a-role), if you keep them in files. igor does not make this folder. |
| `notes.md` | What you have asked igor to remember |
| `tasks/` | Schedules, and queued and finished background tasks |
| `server.lock` | Held by `igor-server` while it runs. Leave it in place. |

Only `workspace/` is reachable by plugins. Add the home folder to
`.gitignore`, or keep it under its own version control if you want history
for the workspace.

## All settings with their defaults

```json
{
  "home": "./igor-home",
  "plugin_mode": "full",
  "disabled_tools": [],
  "commands": {},
  "official_source": true,
  "plugin_sources": {},
  "destinations": {},
  "threads": {},
  "model": {
    "api": "openai",
    "base_url": "http://localhost:11434/v1",
    "name": "qwen2.5-coder",
    "api_key_env": "IGOR_API_KEY",
    "reasoning_effort": "",
    "temperature": null,
    "top_p": null,
    "extra_body": {},
    "draft_num_predict": null,
    "num_batch": null,
    "keep_alive": "",
    "context_tokens": 32768
  },
  "http": {
    "allow_hosts": [],
    "allow_private": false,
    "timeout_seconds": 30,
    "max_body_bytes": 1048576
  },
  "limits": {
    "max_steps": 20,
    "tool_timeout_seconds": 60,
    "max_iterations": 1000000,
    "max_tool_output": 6000,
    "max_file_bytes": 1048576
  },
  "tasks": {
    "max_schedules": 20,
    "max_queued": 10,
    "min_interval_seconds": 300,
    "min_prompt_interval_seconds": 900,
    "max_failures": 3,
    "confirm_schedules": true,
    "auto_approve": [],
    "keep_finished": 200,
    "prompt_timeout_seconds": 7200,
    "plugin_timeout_seconds": 600,
    "max_plugin_timeout_seconds": 7200,
    "chat_idle_seconds": 0,
    "notify": "",
    "max_progress_messages": 10
  },
  "approved_servers": [],
  "profile": "",
  "profiles": {},
  "roles": {}
}
```

A setting that is `null` in the example above can simply be left out. Unknown
setting names are rejected, so a misspelt one is reported when igor starts.

## General settings

| Setting | Meaning |
|---|---|
| `home` | igor's working folder, holding the workspace, chats, logs and notes. Created if missing. It must not be inside the workspace. |
| `workspace` | Optional. Puts the one folder plugins can read and write somewhere other than `workspace` in the home folder. |
| `log_dir` | Optional. Puts session logs somewhere other than `logs` in the home folder. Must be outside the workspace. `""` turns logging off, for plugins too. |
| `plugin_mode` | How the model is told about the plugins in the workspace: `"full"` (the default) puts each in its tool list, `"index"` gives it one line about each in its instructions. See [How the model sees plugins](plugin-modes.md). |
| `disabled_tools` | Built-in tools you never use, such as `["http_get", "svg_to_png"]`. They are left out of what the model is sent, which makes every request smaller, and cannot be called, by schedules either. Any tool under [Built-in tools](built-in-tools.md) can be named except `read_file` and `write_file`: without them igor could not write a plugin, or look at one before changing it. `run_command` can be named too: then only plugins can run your commands. Unknown names are an error. |
| `commands` | Programs outside the workspace that plugins and the model may run by name, such as `ssh` with fixed arguments. None by default. Not possible with a config file inside the workspace. See [Commands](commands.md) for the settings of each. |
| `official_source`, `plugin_sources` | Where plugins can be installed from. See [below](#plugin-sources). |
| `destinations` | Places that notifications can be sent to, by name. See [below](#destinations). |
| `threads` | Plugins that report events, and what comes of those. See [below](#threads). |
| `profile`, `profiles` | Several models to choose from, and which one to use. See [Model profiles](model-profiles.md). |
| `roles` | Purposes to use igor for, each with its instructions, tools and plugins. None by default, besides the built-in role `igor`, which can use everything. Not possible with a config file inside the workspace. See [Roles](roles.md) for the settings of each. |
| `approved_servers` | Addresses of model servers that chats and prompts may move to without asking you. See [Model profiles](model-profiles.md). |

### Plugin sources

```json
{
  "plugin_sources": {
    "friends": "https://github.com/someone/their-plugins",
    "mine": "../my-plugins"
  }
}
```

Each has a short name, of small letters, digits, `-` and `_`, and an
[address](installing.md#addresses): `https`, or a folder, which is relative to that of the
config file. A folder inside the workspace is refused. igor looks for a name in the official
source first and then in these, in the order they have here. `"official_source": false` turns
the built-in one off. Not possible with a config file inside the workspace.

`igor -add-source` and `igor -remove-source` change this entry for you. See
[Installing plugins](installing.md).

### Destinations

```json
{
  "destinations": {
    "ops": { "plugin": "team_notify", "description": "The operations team", "channel": "1234567890" },
    "me": { "plugin": "team_notify", "user": "9876543210" }
  }
}
```

Each has a name, a `plugin` that sends to it, a `description` if you like, and the details
which that plugin needs. A schedule then says `ops`. None by default. Not possible with a
config file inside the workspace. `igor-server` reads them when it starts, so restart it
after a change. See [Notifications](notifications.md#destinations) for the rules, and for what
not to put here.

### Threads

```json
{
  "threads": {
    "errors": {
      "plugin": "watch_lines",
      "args": { "path": "app.log", "word": "ERROR" },
      "events": { "do": "notify", "to": "ops" },
      "max_per_hour": 60,
      "max_restarts": 10
    },
    "orders": {
      "plugin": "new_orders",
      "events": { "do": "run", "plugin": "file_order", "args": { "folder": "orders" } }
    }
  }
}
```

Each has a name, a `plugin` that `igor-server` keeps running and that reports events, and in
`events` what igor does with them. `args`, `max_per_hour`, `max_restarts` and `description` can be left out. None by default. Not possible with a config file inside
the workspace. A new one does not run until you have approved its plugin with
`igor -start-thread <name>`. `igor-server` reads them when it starts, so restart it after a
change. See [Threads](threads.md#settings). With `"do": "ask"` the model answers what people write, for
which the rule has [more settings](answering-messages.md#the-rule). `events` can also be a
[list of rules](threads.md#several-rules).

## Model settings

| Setting | Meaning |
|---|---|
| `model.api` | `"openai"` (the default) for any OpenAI-compatible server, including Ollama, or `"ollama"` for Ollama's own API, which accepts settings the other ignores. |
| `model.base_url` | Base URL of the server's API. For Ollama the same `/v1` address works with either `model.api`. |
| `model.name` | Model to request. |
| `model.api_key_env` | Name of the environment variable holding the API key, if one is needed. |
| `model.reasoning_effort` | For thinking models: `"none"` turns thinking off; other values such as `"low"` or `"high"` depend on the model. Empty uses the model's default. |
| `model.temperature`, `model.top_p` | How varied the model's output is; lower is more repeatable. Left out or `null` uses the server's defaults. |
| `model.extra_body` | Further fields for the top level of every request to the model, for options of a server or provider that igor has no setting for. The values are sent exactly as written; see [Using OpenRouter](openrouter.md) for examples. It cannot contain `model`, `messages`, `tools`, `stream` or `stream_options`, which igor fills in, nor `reasoning_effort`, `temperature` or `top_p`, which have settings of their own. Needs `model.api` set to `"openai"`, because Ollama's own API expects options in another place; anything else is an error. |
| `model.draft_num_predict` | How many tokens the model guesses ahead (speculative decoding). Needs `model.api` set to `"ollama"`; anything else is an error. `0` turns guessing off. The best value depends on the hardware, and too high is slower than none. Left out or `null` uses the model's default. |
| `model.num_batch` | How many prompt tokens Ollama reads at once. Larger reads long text faster but uses more memory and slows the start of each task, because Ollama reads about one batch of the cached instructions again. The two can cancel out, so measure with `igor-eval` before changing it. Needs `model.api` set to `"ollama"`. Left out or `null` uses the model's default. |
| `model.keep_alive` | How long Ollama keeps the model loaded after a request: a duration such as `"30m"`, `"0"` to unload at once, or `"-1"` to keep it loaded until the server restarts. A loaded model answers sooner after a break but holds its memory the whole time. Needs `model.api` set to `"ollama"`. Empty uses the server's default, normally 5 minutes. |
| `model.context_tokens` | Size of the model's context window. igor trims the conversation to stay inside it; see [Conversation memory](conversation-memory.md). With `model.api` set to `"ollama"`, igor also has Ollama run the model with this size. With `"openai"` there is no way to ask for one, so set it to what the server uses. `0` turns trimming off and leaves the size to the server. |

## HTTP settings

| Setting | Meaning |
|---|---|
| `http.allow_hosts` | Host names plugins may contact. Empty means any public host. It does not count for what igor itself fetches to install. |
| `http.allow_private` | For plugins, and for what igor fetches to [install](installing.md): allow loopback, private-network and link-local addresses. |
| `http.timeout_seconds`, `http.max_body_bytes` | Limits on each plugin HTTP request. For a [websocket](threads.md#staying-connected-to-a-service) they are the time for opening it and for sending a message, and the size of one message in either direction. |

## Limits

| Setting | Meaning |
|---|---|
| `limits.max_steps` | Model round trips allowed per message before the turn is stopped. |
| `limits.tool_timeout_seconds` | Wall-clock limit for one tool call, so for a plugin that the model runs in a chat or while it works on a prompt, and for a [notification plugin](notifications.md). A plugin that `igor-server` runs as a job has `tasks.plugin_timeout_seconds` instead. |
| `limits.max_iterations` | Loop iterations a plugin may run in one call, as a job too. Not for a [thread](threads.md), which has no limit. |
| `limits.max_tool_output` | Characters of a tool result passed to the model; the rest is cut off. |
| `limits.max_file_bytes` | Largest file a plugin may read or write. |

## Task settings

| Setting | Meaning |
|---|---|
| `tasks.max_schedules` | How many schedules may exist at once, including paused ones and single runs that are waiting for their moment. |
| `tasks.max_queued` | How many background prompt tasks may be waiting at once. At the limit igor cannot queue another until one starts or is cancelled. `0` allows none. Runs of schedules do not count, nor do tasks waiting for a set time. |
| `tasks.min_interval_seconds` | Shortest interval igor may schedule a plugin at. |
| `tasks.min_prompt_interval_seconds` | Shortest interval igor may schedule a prompt, or a plugin with a summary, at. It is longer, 15 minutes by default, because every run uses the model server. |
| `tasks.max_failures` | Failed runs in a row before a schedule is paused. |
| `tasks.confirm_schedules` | Ask you before igor creates a schedule. With `false`, igor can create them without asking, including with `-p`. |
| `tasks.auto_approve` | A list of the kinds of change to something you approved that are accepted without asking you again. Empty by default. `"plugin_changes"`: a scheduled plugin, or a script it imports, was changed; read [Accepting changes automatically](schedule-changes.md#accepting-changes-automatically) before you use it. `"profile_changes"`: the model profile of a scheduled prompt was changed; see [Model profiles](model-profiles.md). `"secret_use"`: a plugin uses a secret; see [Secrets](secrets.md). Creating a schedule still asks, and so does a change to a plugin of a [thread](threads.md). |
| `tasks.keep_finished` | How many finished task records to keep. `igor-server` deletes older ones, apart from some you have not been told about yet; see [The inbox](inbox.md). |
| `tasks.prompt_timeout_seconds` | How long a background prompt task, or the making of a summary, may run in all before it is stopped. Raise it for long jobs on a slow model. |
| `tasks.plugin_timeout_seconds` | How long a plugin may run that `igor-server` runs as a job: a scheduled plugin, a single run, and the plugin that collects for a summary. A schedule can have [another limit](schedules.md#how-long-a-run-may-take). 600, ten minutes, by default; if you leave it out and `limits.tool_timeout_seconds` is longer, that counts. 86400, a day, at most. The time that messages with `notify()` take to send is not counted. **Only one plugin job runs at a time, so a long one holds up all other scheduled plugins**, and those whose turn comes meanwhile run late. |
| `tasks.max_plugin_timeout_seconds` | The longest time limit that a schedule may have. 7200, two hours, by default, as for prompts, or `tasks.plugin_timeout_seconds` if you set that higher. 86400 at most. igor cannot go over it, so it bounds how long one job can hold up the others. If you lower it, schedules that have more are stopped after this. |
| `tasks.chat_idle_seconds` | Hold prompt tasks, scheduled ones included, and summaries until no chat has been used for this long, such as `300`. `0`, the default, lets them start at any time. |
| `tasks.notify` | The [destination](#destinations) or [notification plugin](notifications.md) that the outcome of schedules and background tasks is sent to, unless they name another or `none`. Empty by default: nothing is sent. `igor-server` reads it when it starts. |
| `tasks.max_progress_messages` | How many messages the plugins of one run may send with `notify()` while it goes on. More are dropped, so that a loop cannot flood a channel. `0` allows none. See [Notifications](notifications.md#messages-during-a-long-job). |
