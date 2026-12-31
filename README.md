# igor

igor is a small agent harness. It connects a chat model to a set of tools, and
every tool is a plugin written in [Mechanical Basic](https://github.com/mechanical-lich/mechanical-basic).
Plugins can only touch one folder on disk, the workspace, and the model can
write new plugins for itself while it works.

New here? [Getting started](GETTING_STARTED.md) walks through building igor,
pointing it at a model, a first conversation, notes, and scheduled work. This
README is the reference.

## How it works

1. You send a message.
2. igor sends the conversation and the list of tools to the model.
3. If the model asks for a tool, igor runs that plugin and sends the result back.
4. Steps 2 and 3 repeat until the model answers without asking for a tool.

Plugins never get direct access to the machine. The only things a script can
do are what igor registers into the interpreter: a handful of file and HTTP
functions, each of which enforces the sandbox rules in Go.

## Setup

Requires Go 1.26 or newer and a chat model server: [Ollama](https://ollama.com),
through either its own API or its OpenAI-compatible one, or any other
OpenAI-compatible endpoint such as LM Studio or a hosted provider. The model
needs to support tool calling.

```bash
make build
cp igor.example.json igor.json
```

`make build` puts `igor`, `igor-server` and `igor-eval` in the `bin/` folder; without
Make, `go build -o bin/ ./cmd/...` does the same. Edit `igor.json` to point at your
model, then run `bin/igor`. `igor-server` is
only needed for scheduled and background work; see Background tasks and
schedules.

The `Makefile` has shortcuts for working on igor. `make` lists them all:

| Command | What it does |
|---|---|
| `make run`, `make server` | Run igor or igor-server from source. Add flags with `ARGS`, as in `make run ARGS="-resume"`. |
| `make build` | Build igor, igor-server and igor-eval for this computer into `bin/` |
| `make dist` | Build igor and igor-server for macOS and Linux into `dist/`, a folder for each platform. `make dist-linux-arm64` builds just one. |
| `make check` | Check formatting, run `go vet` and run the tests |
| `make race` | Run the tests with the race detector, which takes about three times as long. Worth doing after changing `igor-server` |
| `make eval` | Measure reliability. See Measuring reliability. |
| `make clean` | Remove `bin/` and `dist/` |

To work on igor and Mechanical Basic together, uncomment the `replace` line
in `go.mod`, which points at a checkout of that repository beside this one.

## Usage

| Command | What it does |
|---|---|
| `bin/igor` | Open igor on a new chat, using the whole terminal. See The screen. |
| `bin/igor -plain` | Chat line by line instead. Ctrl-C stops the current turn, Ctrl-D quits. |
| `bin/igor -p "..."` | Run one prompt, print the answer and exit. |
| `bin/igor -profile <name>` | Use another model profile. Works with the other flags. See Model profiles. |
| `bin/igor -task <id> -set-profile <name>` | Have a prompt run on another model profile from now on. |
| `bin/igor -profiles` | List the model profiles in the config. |
| `bin/igor -tools` | List the loaded tools and any plugins that failed to load. |
| `bin/igor -resume` | Continue the most recent saved chat. |
| `bin/igor -chats` | List saved chats with their ids. |
| `bin/igor -chat <id>` | Continue a specific saved chat. |
| `bin/igor -delete-chat <id>` | Delete a saved chat and its session logs, without asking first. |
| `bin/igor -tasks` | List schedules and recent background tasks. |
| `bin/igor -task <id>` | Show one task or schedule in full, with its result or error. |
| `bin/igor -inbox` | Show what has happened since you were last told, and any paused schedules. |
| `bin/igor -cancel <id>` | Cancel a task, or remove a schedule. |
| `bin/igor -unpause <id>` | Resume a paused schedule. |
| `bin/igor -approve <plugin>` | Look at a plugin that uses a secret, and decide whether it may. See Secrets. |
| `bin/igor -plugin-log <plugin>` | Show what a plugin has logged. |
| `bin/igor -thinking` | Show the model's thinking as well. Goes with any kind of chat and with `-p`. |
| `bin/igor -config path` | Use a config file other than `./igor.json`. |

While a turn runs, each step igor takes is shown in words, such as
`-> Writing plugin haiku_writer`, with its result on a `<-` line below. Writing a
plugin again is `Changing plugin haiku_writer`, or `Fixing plugin haiku_writer`
if it had failed to load or run earlier in the turn. Every chat is saved after each turn and can be continued later; see Chats
and notes.

`-resume` and `-chat` work with the screen, with `-plain` and with `-p`. The
line-by-line chat is also what you get when input or output is not a terminal,
so piping into igor works, and when `TERM` is `dumb`. It writes the answers to
standard output and everything else to standard error: the steps, what the model
says alongside them and, with `-thinking`, its thinking on lines that start with
`|`. An answer is printed once, when it is complete.

## The screen

A list of views on the left, the chosen one on the right, and at the bottom a
line of keys and a status line. The status line shows the model, about how full
its context window is, and whether `igor-server` is running. Tab and Shift-Tab
move between the views:

| View | What it is for |
|---|---|
| Chat | Talk to igor. Steps appear as they happen, one line each, and the answer as it is written. |
| Chats | Your saved chats, most recently used first. Type to find one by its title. Open or delete one, or start another with New chat at the top. |
| Tasks | Background tasks, newest first, with their status. Open one for its result or error and the path of its log. |
| Schedules | What is set to run, repeatedly or once. When each one runs in words, its next run, how it has gone so far, and why it is paused if it is. The chosen one also shows the start of its latest output. |
| Inbox | What has happened since you were last told, with the latest output of each schedule. Enter opens the run or task for all of it. Opening the view counts as telling you. |
| Notes | What you have asked igor to remember. |

The numbers beside the views are how many entries each has. For Tasks, `1 of 5`
means one of five has not finished. For the Inbox it is how much is new. The
views read igor's files again every second, so work done by `igor-server` shows
up by itself.

| Key | What it does |
|---|---|
| Tab, Shift-Tab | Next or previous view |
| F1, or `?` when nothing is typed | List the keys |
| Esc | Back. In the Chat view, stop the current turn |
| Ctrl-N | New chat, from any view |
| Ctrl-P | Choose the model profile this chat uses |
| Ctrl-C | Stop the current turn. When igor is idle, twice to quit |
| Ctrl-D | Quit, when nothing is typed. A turn in progress is stopped |
| Enter | Send the message, or open the chosen entry |
| Ctrl-J, Alt-Enter or Shift-Enter | New line in the message. Shift-Enter works only in some terminals |
| Up, Down | Earlier and later messages, or move in a list |
| Page Up, Page Down | Scroll |
| Ctrl-O | Choose a tool step with Up and Down; Enter opens it to show the tool's name, its arguments and its result in full, `a` opens all |
| Ctrl-R | Show or hide the model's thinking |
| `x` or Ctrl-X | Delete a note, cancel a task or remove a schedule, after asking. In Chats, Ctrl-X only |
| `r` | Resume a paused schedule |
| `p` | In Tasks and Schedules: choose the model profile a prompt runs on |

While igor works, the line above the input box says which step it is on, what it
is doing and how long the whole turn has taken so far, for example `step 3,
writing plugin haiku_writer, 41s. Esc stops it.` A step is one request to the
model and the tools it asks for. igor can be waiting for the model, thinking,
answering, preparing the next action or running a tool.

Some servers, Ollama included, send nothing at all while the model is writing a
tool call, and then the whole call at once. When a plugin is being written that
can take many seconds. igor cannot know which tool or plugin it will be, so after
a pause in the middle of a reply it says `preparing the next action (probably
writing code)`, or `probably writing code` where there is less room. With a server that does send tool calls as they are written, it
gives the name as soon as that has arrived.

If the model does not say or think anything before the call, there is no reply to
go by. After 5 seconds without one, `waiting for the model` becomes `waiting for
the model (it may be writing code)`, or `waiting (may be writing code)` where
there is less room. The model may also still be reading the conversation; igor
cannot tell the two apart.

Thinking is hidden until you press Ctrl-R, or start igor with `-thinking`. Only
some models think, and not every server passes it on. It is there only to be
looked at: igor does not send it back to the model or save it, so it is gone when
you open the chat again.

A stopped or failed turn is not remembered by igor, and the Up key brings the
message back so you can change it. Opening another chat while igor is working
asks first, because it stops the turn.

When igor wants to create a schedule, or run a plugin that uses a secret, a
question takes over the screen. Type `yes` and press Enter to approve it; anything
else refuses. If the question is too long for the window you have to scroll to its
end before a yes counts.

Text from tools, files and the web is shown with its control characters replaced
by visible symbols such as `␛`, so that it cannot change the screen. Answers are
shown with their headings, lists, bold text and code set apart, and the rest as
the model wrote it.

It needs a window of at least 40 columns by 12 rows. Below 72 columns the list
of views is hidden, but the keys still work. It does not use the mouse.

## Configuration

All settings are optional; anything left out uses the default shown. Relative
paths are resolved from the folder containing the config file.

Everything igor creates goes in one folder, its home, which is `igor-home`
beside the config file unless you change it:

| In the home folder | Contents |
|---|---|
| `workspace/` | The files plugins can read and write, including `plugins/` |
| `chats/` | Saved conversations |
| `logs/` | Session logs, and in `logs/plugins/` what plugins log |
| `secrets.json` | Keys that plugins may use, if you make this file. See Secrets. |
| `notes.md` | What you have asked igor to remember |
| `tasks/` | Schedules, and queued and finished background tasks |
| `server.lock` | Held by `igor-server` while it runs. Leave it in place. |

Only `workspace/` is reachable by plugins. Add the home folder to
`.gitignore`, or keep it under its own version control if you want history
for the workspace.

```json
{
  "home": "./igor-home",
  "plugin_mode": "full",
  "disabled_tools": [],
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
    "chat_idle_seconds": 0
  },
  "approved_servers": [],
  "profile": "",
  "profiles": {}
}
```

| Setting | Meaning |
|---|---|
| `home` | igor's working folder, holding the workspace, chats, logs and notes. Created if missing. It must not be inside the workspace. |
| `workspace` | Optional. Puts the one folder plugins can read and write somewhere other than `workspace` in the home folder. |
| `log_dir` | Optional. Puts session logs somewhere other than `logs` in the home folder. Must be outside the workspace. `""` turns logging off, for plugins too. |
| `plugin_mode` | How the model is told about the plugins in the workspace: `"full"` (the default) puts each in its tool list, `"index"` gives it one line about each in its instructions. See How the model sees plugins. |
| `disabled_tools` | Built-in tools you never use, such as `["http_get", "svg_to_png"]`. They are left out of what the model is sent, which makes every request smaller, and cannot be called, by schedules either. Any tool under Built-in tools can be named except `read_file` and `write_file`: without them igor could not write a plugin, or look at one before changing it. Unknown names are an error. |
| `model.api` | `"openai"` (the default) for any OpenAI-compatible server, including Ollama, or `"ollama"` for Ollama's own API, which accepts settings the other ignores. |
| `model.base_url` | Base URL of the server's API. For Ollama the same `/v1` address works with either `model.api`. |
| `model.name` | Model to request. |
| `model.api_key_env` | Name of the environment variable holding the API key, if one is needed. |
| `model.reasoning_effort` | For thinking models: `"none"` turns thinking off; other values such as `"low"` or `"high"` depend on the model. Empty uses the model's default. |
| `model.temperature`, `model.top_p` | How varied the model's output is; lower is more repeatable. Left out or `null` uses the server's defaults. |
| `model.extra_body` | Further fields for the top level of every request to the model, for options of a server or provider that igor has no setting for. The values are sent exactly as written; see Using OpenRouter for examples. It cannot contain `model`, `messages`, `tools`, `stream` or `stream_options`, which igor fills in, nor `reasoning_effort`, `temperature` or `top_p`, which have settings of their own. Needs `model.api` set to `"openai"`, because Ollama's own API expects options in another place; anything else is an error. |
| `model.draft_num_predict` | How many tokens the model guesses ahead (speculative decoding). Needs `model.api` set to `"ollama"`; anything else is an error. `0` turns guessing off. The best value depends on the hardware, and too high is slower than none. Left out or `null` uses the model's default. |
| `model.num_batch` | How many prompt tokens Ollama reads at once. Larger reads long text faster but uses more memory and slows the start of each task, because Ollama reads about one batch of the cached instructions again. The two can cancel out, so measure with `igor-eval` before changing it. Needs `model.api` set to `"ollama"`. Left out or `null` uses the model's default. |
| `model.keep_alive` | How long Ollama keeps the model loaded after a request: a duration such as `"30m"`, `"0"` to unload at once, or `"-1"` to keep it loaded until the server restarts. A loaded model answers sooner after a break but holds its memory the whole time. Needs `model.api` set to `"ollama"`. Empty uses the server's default, normally 5 minutes. |
| `model.context_tokens` | Size of the model's context window. igor trims the conversation to stay inside it; see Conversation memory. With `model.api` set to `"ollama"`, igor also has Ollama run the model with this size. With `"openai"` there is no way to ask for one, so set it to what the server uses. `0` turns trimming off and leaves the size to the server. |
| `http.allow_hosts` | Host names plugins may contact. Empty means any public host. |
| `http.allow_private` | Allow loopback, private-network and link-local addresses. |
| `http.timeout_seconds`, `http.max_body_bytes` | Limits on each plugin HTTP request. |
| `limits.max_steps` | Model round trips allowed per message before the turn is stopped. |
| `limits.tool_timeout_seconds` | Wall-clock limit for one tool call. |
| `limits.max_iterations` | Loop iterations a plugin may run in one call. |
| `limits.max_tool_output` | Characters of a tool result passed to the model; the rest is cut off. |
| `limits.max_file_bytes` | Largest file a plugin may read or write. |
| `tasks.max_schedules` | How many schedules may exist at once, including paused ones and single runs that are waiting for their moment. |
| `tasks.max_queued` | How many background prompt tasks may be waiting at once. At the limit igor cannot queue another until one starts or is cancelled. `0` allows none. Runs of schedules do not count, nor do tasks waiting for a set time. |
| `tasks.min_interval_seconds` | Shortest interval igor may schedule a plugin at. |
| `tasks.min_prompt_interval_seconds` | Shortest interval igor may schedule a prompt, or a plugin with a summary, at. It is longer, 15 minutes by default, because every run uses the model server. |
| `tasks.max_failures` | Failed runs in a row before a schedule is paused. |
| `tasks.confirm_schedules` | Ask you before igor creates a schedule. With `false`, igor can create them without asking, including with `-p`. |
| `tasks.auto_approve` | A list of the kinds of change to something you approved that are accepted without asking you again. Empty by default. `"plugin_changes"`: a scheduled plugin, or a script it imports, was changed; read Accepting changes automatically before you use it. `"profile_changes"`: the model profile of a scheduled prompt was changed; see Model profiles. `"secret_use"`: a plugin uses a secret; see Secrets. Creating a schedule still asks. |
| `tasks.keep_finished` | How many finished task records to keep. `igor-server` deletes older ones, apart from some you have not been told about yet; see The inbox. |
| `tasks.prompt_timeout_seconds` | How long a background prompt task, or the making of a summary, may run in all before it is stopped. Raise it for long jobs on a slow model. |
| `tasks.chat_idle_seconds` | Hold prompt tasks, scheduled ones included, and summaries until no chat has been used for this long, such as `300`. `0`, the default, lets them start at any time. |
| `profile`, `profiles` | Several models to choose from, and which one to use. See Model profiles. |
| `approved_servers` | Addresses of model servers that chats and prompts may move to without asking you. See Model profiles. |

A setting that is `null` in the example above can simply be left out. Unknown
setting names are rejected, so a misspelt one is reported when igor starts.

### Model profiles

If you use more than one model, give each a profile: a name, and the settings that
suit that model.

```json
{
  "profile": "qwen4",
  "model": {
    "api": "ollama",
    "base_url": "http://localhost:11434/v1",
    "keep_alive": "2h"
  },
  "profiles": {
    "qwen4": {
      "description": "Good at tools and at writing plugins.",
      "model": { "name": "qwen4:latest", "reasoning_effort": "low", "draft_num_predict": 1 }
    },
    "muse": {
      "description": "Good at stories and long prose. Poor at writing plugins.",
      "model": { "name": "muse-glimmer-1.5:latest", "context_tokens": 65536 },
      "write_plugins": false
    }
  }
}
```

`profile` names the one to use. To use another, start `igor`, `igor-server` or
`igor-eval` with `-profile muse`. `bin/igor -profiles` lists them. The profile in use
and the address of its server are shown when a chat starts and when `igor-server`
starts, and the profile is in the bottom line of the screen.

A profile holds only what differs. Everything it leaves out comes from the rest of
the config, and `null` puts a setting back to igor's default. It can have:

| In a profile | Meaning |
|---|---|
| `description` | What the model is good and bad at. The model you chat with reads this when it chooses who does a task. |
| `model` | Any of the `model` settings. `extra_body` replaces the shared one as a whole. |
| `limits` | `max_steps` and `max_tool_output` only. |
| `plugin_mode` | As in the rest of the config. |
| `write_plugins` | `false` for a model that writes plugins badly. It can still use them, and write any other file, but nothing in the `plugins` folder can be created, changed or deleted, by the model or by a plugin it runs. Its instructions leave out how to write plugins, which makes every request shorter. |

A profile cannot change folders, network access or the settings for tasks, so
choosing another model never changes what plugins may reach.

- **Keys.** A profile with a `base_url` of its own does not get the shared
  `api_key_env`, as that would send one server's key to another. Name the key's
  variable in the profile, even if the address is the same.
- **Another `api`.** Shared settings that only the other `api` accepts, such as
  `keep_alive`, are dropped. One that the profile sets itself is an error.
- **Mistakes.** Every profile is checked when igor starts, not only the one in use.
  If there are profiles, one has to be chosen, by `profile` or `-profile`.

**In a chat.** Press Ctrl-P to choose another profile, or type `/profile <name>` with
`-plain`; `/profile` alone lists them. The conversation goes on with the new model,
which first reads all of it again. A new chat starts on the config's profile. A saved
chat goes on with the one it last used, unless you give `-profile`.

**For prompts that run by themselves.** A background task or scheduled prompt runs on
the profile of the chat that made it, and keeps it: starting `igor-server` or a chat
with another profile does not move it.

The model can also choose another profile for such a prompt, if you ask for one or if
its `description` clearly fits the job better: with a profile described as good at
stories, "write me a story every evening" can run there while you chat on your usual
model. So say in each `description` what the model is good and bad at. If the profile
is on another server than the chat, igor asks you first, even for a background task,
unless the server is in `approved_servers`. With `-p`, where nobody can answer, it is
refused.

The question that asks you to approve a
schedule names the model and server. To change the profile afterwards, press `p` on
it in the Tasks or Schedules view and choose, or use:

```bash
bin/igor -task <id> -set-profile muse
```

A task that is running cannot be changed. If a schedule has a run in progress, that
run keeps its profile and the change counts from the next. Plugin tasks do not use a
model, so they have no profile, except those with a summary: that is made on the
profile, and everything here about scheduled prompts goes for it too. The model can choose a profile when it makes a task,
but has no way to change it afterwards.
Prompts from before you had profiles stay on the one `igor-server` uses when it first
runs them. `igor-server` reads the config when it starts, so restart it after changing
profiles.

**Going to another server.** Before a chat, or a prompt you change, moves to a model
server at another address, igor names both and asks. For a chat, everything said so
far is sent there, with your notes and what tools returned. It asks each time a chat
moves, and also if the address of its profile was changed in the config. With `-p`
there is nobody to ask, so nothing is sent. Servers in `approved_servers` are never
asked about:

```json
"approved_servers": ["http://localhost:11434"]
```

A server is known by its scheme, host and port, not by the name of a profile. Only
the config can approve one, and a config file inside the workspace cannot.

**If a profile changes in the config.** If its server address, `api`, model name or
`extra_body` is not what it was when you approved a scheduled prompt, the schedule is
paused. Resuming it shows what changed and asks. A one-off or background prompt fails
instead. Other settings, such as `temperature` or `keep_alive`, can be changed freely.
If the profile is no longer there, give the prompt another one. With
`"profile_changes"` in `tasks.auto_approve`, changed profiles are accepted without
asking, **even if they lead to another server**, and the inbox tells you.

### Tuning a local model

On a local server most of a turn is spent by the model reading and writing,
so these are the settings that change how fast igor feels:

| Setting | Effect |
|---|---|
| `limits.max_tool_output` | The largest lever measured so far. Every character of tool output is read by the model, and re-read whenever the server's cache is lost. Lowering this from 20,000 to 6,000 roughly halved run times in testing. Too low and the model sees too little of a file to work with. |
| `model.reasoning_effort` | `"none"` or `"low"` shortens the model's thinking. In testing on simple tasks, turning thinking off saved a few seconds per step without costing accuracy; harder tasks may need it. |
| `model.api`, `model.draft_num_predict`, `model.num_batch` and `model.keep_alive` | With `"api": "ollama"`, igor talks to Ollama's own endpoint, which accepts runtime options the OpenAI-compatible one silently ignores. `draft_num_predict` and `num_batch` are two of them, and their best values depend on the hardware. `keep_alive` avoids waiting for the model to load again after a break. |
| `plugin_mode` | `"index"` keeps the prompt small when there are many plugins, and saves reading the conversation again after one is written. How reliably your model works with it has to be measured; see Measuring reliability. |
| `model.temperature` | Does not change speed, but a lower value makes the model's plugins more consistent from run to run, which means fewer retries. |
| `model.context_tokens` | With `"api": "ollama"` this sets the size, and a larger one takes more memory. Otherwise keep it equal to the server's. It decides when igor trims the conversation, and each trim makes the server re-read what is left. |

Measure rather than guess: `igor-eval` runs the same tasks under any config
file and reports average time per run, so two configs can be compared
directly. See Measuring reliability. Results are only comparable when nothing
else is using the model server at the same time.

### Using OpenRouter

[OpenRouter](https://openrouter.ai) offers many hosted models behind one
OpenAI-compatible API. This section follows its documentation; igor has not been
tested against the live service.

Two things differ in kind from a server of your own:

- **Your data goes to a third party.** Every request sends igor's instructions,
  your notes, the conversation so far and the contents of any file a tool
  returned to OpenRouter, and on to the provider that runs the model.
- **You pay for every token.** That includes scheduled and background prompts,
  which run with nobody watching. igor has no spending cap, so set one with
  OpenRouter, for example a credit limit on the key.

```json
"model": {
  "api": "openai",
  "base_url": "https://openrouter.ai/api/v1",
  "name": "<provider>/<model>",
  "api_key_env": "OPENROUTER_API_KEY",
  "context_tokens": 131072,
  "extra_body": {
    "provider": {"data_collection": "deny"},
    "reasoning": {"effort": "low"}
  }
}
```

- `api_key_env` is the name of the environment variable that holds the key, not
  the key itself. Set it for `igor-server` too.
- Pick a model that supports tool calling; igor cannot work without it. Set
  `context_tokens` to that model's context window. As every token read is paid
  for, a lower value also limits what a long chat costs per request.
- Remove `draft_num_predict`, `num_batch` and `keep_alive` if you have set them.
  They are for Ollama only, and igor refuses them with `"api": "openai"`.
- `provider` controls where requests may go. `{"data_collection": "deny"}` leaves
  out providers that may keep your data, and `{"zdr": true}` allows only those
  that promise to retain none.
- `reasoning` is OpenRouter's own form of the thinking setting: an `effort` of
  `max`, `xhigh`, `high`, `medium`, `low`, `minimal` or `none`. Use it in place of
  `model.reasoning_effort`, which igor sends in OpenAI's form, not together with
  it.

If a server limits how often it may be asked, igor waits as long as the server
says, or some seconds if it does not say, and tries again, three attempts in all.
If the server asks for more than a minute, the turn ends with an error that says
how long. Running out of credit ends the turn at once.

## The sandbox

**Files.** Every path a plugin uses is resolved inside the workspace. `..`
cannot climb out, a leading `/` means the workspace root, and symlinks that
point outside the workspace are refused. Error messages do not reveal host
paths. A file is replaced in one step, so nothing that reads it at that moment,
in igor or outside it, gets a part of the new text. Until then the new text is in
a file beside it whose name begins with `.igor-saving-`; plugins cannot see or use
such names. Text is appended to the file itself.

**Network.** Only `http` and `https` are allowed. By default, requests to
loopback, private-network, link-local and cloud-metadata addresses are
refused. The check is made on the address actually connected to, so it also
covers redirects and host names that resolve to a private address. Set
`allow_hosts` to restrict plugins to specific hosts.

**Runaway scripts.** Each tool call is stopped at the timeout or the
iteration limit, whichever comes first. A script cannot catch either.

**What is not sandboxed.** igor's own connection to the model is not subject
to the network rules.

**Keys and tokens.** Do not put them in the workspace, where the model can read them.
See Secrets.

## Plugins

A plugin is a `.bas` file in `workspace/plugins/`. It defines two functions:

```basic
function manifest()
    return {
        "name": "word_count",
        "description": "Count the words in a workspace file.",
        "params": [
            {"name": "path", "type": "string", "description": "File to count", "required": true}
        ]
    }
endfunction

function run(args)
    let text = file_read(args["path"])
    return len(split(trim(text), " "))
endfunction
```

- `manifest()` returns the tool's name, a description for the model, and its
  parameters. `type` is a JSON schema type, or an array of them if several are
  accepted, and defaults to `string`.
- `run(args)` receives the arguments as a map and returns the result. Strings
  are passed to the model as they are; arrays and maps are sent as JSON.
  Anything the plugin `print`s is included before the return value.

Plugins are rescanned on every step, so a new or edited file can be run
immediately. If a plugin fails to load, the error, with the offending line, is
reported to the model alongside the result of the tool call that wrote it.

A plugin that loads can still draw a warning. igor runs Mechanical Basic's
lint over each new or edited plugin, which flags code that runs without an
error but often does the wrong thing: a `let` inside a `for` loop that
re-declares an outer variable, the result of a function such as `push` or
`sort` being thrown away, dividing two whole numbers, and an `if` with a
statement after `then` that is later closed by an `endif`. Warnings are
reported to the model once, when the file is written.

Shared code goes in `workspace/plugins/lib/<name>.bas` and is loaded with
`import "name"`. Files there are not tools themselves. Editing one reloads the
plugins that import it.

### How the model sees plugins

Model servers cache the prompt they have already read, and the tool list sits at
its start. Changing the list discards that cache, and the whole conversation is
read again: tens of seconds on a local model. `plugin_mode` offers two ways of
dealing with that.

**`"full"`**, the default. Every plugin is in the model's tool list with all its
parameters described. The list is held fixed during a turn: a plugin written in
that turn is called through the built-in `run_plugin` tool, with its name and
arguments, and joins the list on the next turn. Each plugin adds to every
request, and the turn after one is written or changed reads the conversation
again.

**`"index"`**. The tool list holds only igor's own tools, so it never changes.
Workspace plugins are listed at the end of the instructions, one line each:

```
- csv_head(path, [count integer "Rows to show; default 5"]): "Show the first rows of a CSV file."
```

A line is meant to be enough to call the plugin. Arguments in brackets are
optional, and each is text unless a type follows its name. After that comes the
argument's description from the manifest, cut to about 70 characters and left out
if it adds nothing to the rest of the line, as for `path` here. The values an
argument accepts are known to the model only from that description, so a plugin
works best if it names them early: `"T1, T2 or T3"`. The descriptions in one line
are limited to 240 characters together, required arguments first. The plugin's
own description is cut to about 60. Line breaks and anything that could pass for
a heading or an instruction are taken out of all of them.

The model calls every plugin through `run_plugin`. If a line is not enough,
another tool, `describe_plugin`, gives all the details. For the 33 plugins in
`eval/plugins` a line is 153 characters on average and a full definition 359.

The list in the instructions is not rewritten each time a plugin changes, as
that would cost the same re-read. The model is kept up to date like this:

| What happens | How the model finds out |
|---|---|
| It writes, edits, renames or deletes a plugin | The result of that tool call says which plugins are ready, with their arguments, and which are gone |
| The conversation is trimmed, which can remove such a result | The list is rewritten. Most of the conversation has to be read again then anyway |
| Something else adds a plugin or changes its arguments: you, a background task, another chat, or a turn that failed or was stopped | The list is rewritten at the start of the next turn. This costs a re-read, but nothing else would tell the model |
| Something else deletes a plugin, or changes only what it does or says | The list stays until it is next rewritten. Calling a plugin that is gone gives an error naming the closest ones there are |
| You open a saved chat, or go to another and come back | The chat starts with the current list |

In both modes a call that leaves out a required argument fails with the names of
what is missing and of what the plugin takes. In index mode the result also says
so if the model gave an argument the plugin does not have.

### Built-in tools

These are compiled into igor and cannot be replaced by a workspace plugin of
the same name:

| Tool | What it does |
|---|---|
| `read_file`, `write_file`, `list_files`, `delete_file` | Work with workspace files |
| `http_get` | Fetch a URL |
| `mermaid_to_svg` | Convert a Mermaid diagram, given as text or as a file, to an SVG file |
| `svg_to_png` | Convert an SVG file to a PNG file, optionally scaled |
| `query_csv` | Answer a question about a CSV file: filter rows, then list them, or count, sum, average, min or max them, per group if wanted |
| `export_csv` | Write rows of data to a CSV file |
| `export_json` | Write data to a JSON file |

The conversions are done inside igor; no browser, Node or other program is
needed. Mermaid diagrams are drawn by
[go-mermaid](https://github.com/zkrebbekx/go-mermaid), an independent
implementation, so the layout differs from mermaid.js.

`svg_to_png` covers shapes, paths, text, gradients, arrowheads and simple CSS.
It does not support embedded images, filters, masks, clipping, patterns or
HTML inside an SVG, and it uses its own fonts, which have no Chinese, Japanese,
Korean or emoji characters. Anything left out is named in the tool's result.

`export_csv` and `export_json` write keys in alphabetical order, because maps
do not keep the order they were written in. For CSV, pass `columns` to choose
the order.

`query_csv` called with only a `path` shows the columns, five sample rows and
the number of rows. Otherwise it says how many rows matched, and marks a list
that `limit` has cut short (20 rows or groups by default). A sorted list always
includes the column it is sorted by, and comes with how its values were compared
and whether the limit fell in the middle of a tie. It compares and sorts by these
rules:

- Two numbers compare as numbers. Two ISO dates or timestamps compare as
  moments, where a day alone means its start; if either has no time zone, zones
  are ignored. Anything else compares as text, case included.
- Blank cells never match `<`, `<=`, `>` or `>=`, and sort last in either
  direction. Numbers sort before dates, and dates before other text.
- `sum` and `avg` skip blank cells and say how many. Any other cell that is not
  a number, such as `$5` or `1,200`, is an error. Results that are not whole
  are rounded to 6 decimal places.
- Dates such as `11/30/2026` are refused where order matters, rather than put
  in the wrong order.

### Functions available to plugins

| Function | Result |
|---|---|
| `file_read(path)` | File contents |
| `file_write(path, text)` | Replaces the file, creating folders as needed |
| `file_append(path, text)` | Adds to the end of the file |
| `file_exists(path)` | `true` or `false` |
| `file_list(path)` | Array of names; folders end in `/` |
| `file_delete(path)` | Removes one file or one empty folder |
| `dir_create(path)` | Creates a folder and any missing parents |
| `http_get(url)` | Response body; fails unless the status is 2xx |
| `http_request(method, url, body, headers, secret)` | `{"status", "body", "headers"}`; `body`, `headers` and `secret` are optional. `secret` is the name of one that igor adds to the address; see Secrets |
| `secret(name)` | The value of a secret; see Secrets |
| `log_write(text)` | Adds a line with the time to the plugin's own log, for you to read with `bin/igor -plugin-log <plugin>`. The model does not see it. The oldest lines go when the file is over 512 KB |
| `csv_parse(text [, delimiter])` | Array with one map per data row, keyed by the header names; all values are strings |
| `now()`, `now("utc")` | The current moment as text, such as `2026-12-24T19:36:03-05:00` |
| `today()` | The local date, such as `2026-12-24` |
| `timestamp()`, `timestamp(when)` | Seconds since 1970, now or for a given moment |
| `date_format(when, pattern)` | A moment as text. The pattern uses `YYYY MM DD HH mm ss`, plus `YY`, `MMM`, `MMMM`, `ddd`, `dddd`; text in `[brackets]` is copied as it is |
| `date_add(when, amount, unit)` | The moment that many units later, or earlier if negative. Months and years follow the calendar: a month after 31 January is the last day of February |
| `date_diff(from, to, unit)` | Whole units between two moments, negative if `to` is earlier |
| `date_part(when, part)` | One field as a number: `year`, `month`, `day`, `hour`, `minute`, `second` or `weekday` (Monday is 1, Sunday is 7) |
| `csv_stringify(rows [, columns])` | CSV text from an array of maps, or of arrays; `columns` sets which columns and their order |
| `mermaid_to_svg(text [, theme])` | SVG text; the theme is `default`, `dark`, `neutral`, `forest` or `base` |
| `svg_to_png(svg [, scale])` | `{"data", "width", "height", "skipped"}`; pass `data` to `file_write` |

Wherever a date is expected, a function accepts a date (`2026-12-24`), a date
and time with or without a zone (`2026-12-24T19:36:03Z`, `2026-12-24 19:36`), or
seconds since 1970. A time without a zone is read as local time. Units are
`seconds`, `minutes`, `hours`, `days`, `weeks`, `months` and `years`.

Plus everything in Mechanical Basic's own library: strings, maps, arrays, JSON
and math. See its
[extended language reference](https://github.com/mechanical-lich/mechanical-basic/blob/main/docs/extended-language.md).

## Secrets

A plugin that talks to a service often needs a key or a token. Keep these in
`secrets.json` in igor's home folder, where no plugin and no tool of the model can
read them. Do not put them in the workspace, and do not type them in a chat.

```bash
cp secrets.example.json igor-home/secrets.json
```

```bash
chmod 600 igor-home/secrets.json
```

```json
{
  "github": {
    "description": "GitHub token that can read issues",
    "env": "GITHUB_TOKEN",
    "hosts": ["api.github.com"]
  }
}
```

The name may have letters, digits and `_`. For each secret:

| Setting | Meaning |
|---|---|
| `description` | What it is for. You and the model see this. |
| `value` | The secret itself, at least 8 characters. |
| `env` | In place of `value`: the environment variable that holds it. Set it for `igor-server` too. |
| `hosts` | Optional. The hosts it may be sent to, such as `api.github.com`. A name alone means the usual port, 443 for `https` and 80 for `http`. For another, add it: `api.example.com:8443`, or `[::1]:8080` for an IPv6 address. Then only that port is allowed. Left out or empty, the secret may be sent to **any host**. |
| `query` | Only for a service that wants its key in the address: the name of the query parameter, such as `appid`. It needs `hosts` as well. |
| `send` | Set to `false` for a key that should never leave this computer, such as one for decoding a file. A plugin can still get it with `secret()`, but igor refuses any request that contains it, to any host. Not together with `hosts` or `query`. |

igor does not start if there is a mistake in the file, or if the file is inside the
workspace. It warns you if other users of the computer can read it. A change to the
file counts at once, for `igor-server` too, but a chat that is open tells its model
about new secrets only once you open it again. Without the file there are no secrets,
and nothing is different.

**How a plugin uses one.** Usually you just ask igor for the plugin. The model is
told the names, descriptions and hosts of your secrets, never the values, and writes:

```basic
function run(args)
    let headers = {"Authorization": "Bearer " + secret("github")}
    let reply = http_request("GET", "https://api.github.com/issues", "", headers)
    return len(json_parse(reply["body"]))
endfunction
```

For a secret with `query`, the plugin gives its name as the fifth argument, and igor
adds it to the address. The script never holds the value:

```basic
let reply = http_request("GET", "https://api.weather.example/now?city=Oslo", "", {}, "weather")
```

The name has to be written out in quotes, in the plugin or in a script it imports, so
that igor can tell which secrets a plugin uses by reading it. Any other name is
refused when the plugin runs. A secret can only be used while `run` is running, not in
`manifest()` or outside the functions.

**What protects a secret.** Its value is handed to code that the model wrote, so there
are four things around it:

1. **You approve the plugin.** Before a plugin that uses a secret runs for the first
   time, igor asks you. It names the secrets and their hosts. Answer `yes` to approve,
   `show` to see the code first, and anything else to refuse. The answer counts for
   exactly this code: if the plugin, or a script it imports, is changed, you are asked
   again, and `show` begins with what is different.
2. **It goes only to its hosts,** if you list them. A request with the value in its
   address, headers or body is not sent to a host or port that is not on the list,
   nor is a redirect to one followed. Without a list it may go to any host, the
   question to you says so, and your approval is all that decides where it goes. With
   or without a list, the address has to be `https`, except for a private address if
   `http.allow_private` is on.
3. **A check of the code.** When a plugin is written, igor looks for places where the
   value, or something worked out from it such as its length, could be read: a
   `print` or a `return`, for example. The model is told, and the question to you has a
   warning.
4. **Blanking.** Wherever text leaves a plugin, the value is replaced with
   `[secret github]`: in its result, what it prints, its errors and its log. Chats,
   session logs and the records of tasks are made from that. The summary of a scheduled
   plugin is made from the same, and is itself blanked too. `file_write` and
   `file_append` refuse text with a secret in it.

**When there is nobody to ask,** as with `-p`, in a background task or in a scheduled
run, the plugin does not run. The error says why, and the plugin is in your inbox until
you decide. Press Enter on it in the Inbox view, or use:

```bash
bin/igor -approve <plugin>
```

This runs nothing. If you schedule a plugin that uses a secret, igor asks about the
secret then, and the question about the schedule names it as well.

With `"secret_use"` in `tasks.auto_approve`, plugins may use secrets without asking
you, and the inbox tells you which did. That gives up the first protection. A plugin
with a warning from the check is never approved in this way.

Approvals are kept in `tasks/secret-uses.json` in the home folder. To take one back,
delete its entry there.

**What this does not do:**

- A secret with no `hosts` can be sent anywhere by a plugin you approved, and a
  redirect can take it to another host. List the hosts wherever you know them, and
  give a key that is never meant to be sent `"send": false`.
- Plugins have no functions for decrypting or hashing yet, so a key for decoding is
  only of use to a script that does the decoding itself.
- A plugin you approved can still misuse a key on the key's own hosts, for example to
  delete something. Give igor keys that can do no more than they need to.
- Blanking and the host check look for the exact text, and for it in base64,
  URL-encoded and as written in JSON. A script that reverses the value or takes it
  apart gets past both, and may get past the check of the code. Your approval is what
  guards against that, so look at the code.
- Only the secret itself is protected, not what a service answers. What a plugin
  fetches or decrypts with a key can be read by the model like anything else. With a
  summary on a schedule, it is sent to the model on every run, on the server of the
  profile you chose for it.
- A secret that you type in a chat yourself is sent to the model and saved.

## Chats and notes

**Chats.** Each conversation is saved to `chats/` in the home folder after
every completed turn, so quitting or a crash loses at most the turn in
progress. `bin/igor -chats` lists them, most recently used first, with an id,
the number of turns and how each one started. `bin/igor -resume` continues the
latest and `bin/igor -chat <id>` a particular one, and the Chats view does all of
this without leaving igor. A resumed chat uses igor's
current instructions, notes and list of plugins, not the ones it was saved with. A chat that
was trimmed to fit the model's memory is saved in its trimmed form; the
session logs still hold the full text.

Deleting a chat, in the Chats view or with `-delete-chat`, removes its file and
every session log that belongs to it, because the logs hold the same
conversation in full. It cannot be undone. Files igor made in the workspace, and
tasks and schedules set up in the chat, are left alone. If the chat is also open
in another igor, its next turn there saves it again.

**Notes.** igor remembers nothing from one chat to the next except notes.
Ask it to remember something ("remember that reports go in the reports
folder") and it saves a one-line note; ask it to forget something and it
removes the matching note. Notes are loaded into the instructions of every
new session. igor is told to save a note only when you ask, never on its own
initiative, because a wrong note would mislead every later session.

Notes are kept in `notes.md` in the home folder, one per line, and you can
edit the file by hand. A single note is limited to 500 characters and the
file to 6,000, since all of it is read by the model at the start of every
session.

Chats and notes are outside the workspace, so plugins cannot read or change
them. The model can only change notes through its `remember` and `forget`
tools.

## Background tasks and schedules

`igor-server` is a second program that does work while nobody is at the
prompt. Leave it running in a terminal, with the same config file as `igor`:

```bash
bin/igor-server
```

It prints a line for each thing it does. Ctrl-C stops it: a plugin that is
running finishes first, and a prompt task is interrupted and marked as failed.
A second Ctrl-C quits at once. Only one server can run per home folder.

There are two kinds of task, and a plugin can have a summary added:

| Kind | What happens | Use it for |
|---|---|---|
| Plugin | Runs one plugin with fixed arguments. The model is not involved. | Anything a script can do, above all recurring work |
| Plugin with a summary | Runs one plugin, then asks the model once, without any tools, to put what it returned into words | Recurring reports, such as what is new in a log |
| Prompt | Gives a prompt to the model in a new conversation with your notes and igor's usual tools | One-off jobs that need judgement, and recurring ones that need it, or fresh writing, every time |

**Asking for one.** Ask igor in a chat, for example "generate the sales report
every weekday at 8am" or "check the site every 12 hours". igor writes a plugin,
runs it once to check it, and schedules it. From then on the server runs the
plugin directly. For a one-off job, ask igor to do it in the background.

If every run needs the model, igor schedules a prompt instead: for example
"write a new haiku every morning" or "look through the project every Friday and
tell me what needs attention". Each run is a new conversation, but it can look up its own
last 20 answers, so "a haiku you have not written before" or "what has changed
since yesterday" works. igor should use a plugin wherever a script can do the job,
because it is quicker, does the same thing every time and leaves the model
server free.

Either kind can also run just once, later: "remind me in 10 minutes", "fetch the
results tomorrow at 9". And a repeating one can start right away: "write a haiku
every 15 minutes, starting now".

A prompt task sees nothing of the chat that started it, and cannot schedule or
queue further work.

**Collecting, then summarizing.** For a report on data, a plugin collects and the
model only words it. Ask for it in a chat: "every morning at 8, tell me in three
lines what is new in logs/auth.log since yesterday". igor writes a plugin that
gathers the data, tests it, and schedules it with an instruction for the summary.
Each run then has two steps:

1. The plugin runs, like any scheduled plugin. If it fails, the run fails.
2. The model is asked once. It is given the instruction, what the plugin returned
   and the previous summary, and nothing else: not your notes, not the chat. It has
   no tools. What it answers is the result of the run and appears in the inbox.

The plugin decides whether there is anything to report. If not, the model is not
asked, and the run is recorded as having nothing to report. The plugin says so by
returning a map with `"notify": false`, or by returning nothing, blank text or an
empty list or map without printing anything. For example:

```basic
function manifest()
    return {"name": "failed_logins", "description": "Collect today's failed logins."}
endfunction

function run(args)
    let found = []
    for each entry in split(file_read("logs/auth.log"), "\n")
        if startswith(entry, today()) and contains(entry, "Failed password") then
            found = push(found, entry)
        endif
    next
    return {"notify": len(found) > 5, "data": found}
endfunction
```

If the map has `"data"`, that is what the model is given. Otherwise it is given
everything the plugin returned, and whatever it printed. `notify` must be `true` or
`false`; anything else fails the run. Text that merely looks like such a map does not
count, so a line in a log cannot silence the report.

The record of a run keeps the first 50,000 characters of what was collected, also if
the summary fails, and `bin/igor -task <id>` shows it below the summary. If that is too
much for `model.context_tokens`, the model gets the beginning, with a mark where it was
cut, so a plugin should put what matters most first. The previous summary is cut in the
same way if it is long.

The first step runs with the plugin tasks and the second waits its turn with the
prompts, so a summary can be late when a long prompt is running, but holds up no other
plugin. If `igor-server` stops in between, or while the model is writing, the summary
is made when it runs again, from what was already collected. The shortest interval is
the one for prompts. A summary has a model profile, as a prompt does; see Model
profiles. It can also be added to a single run. To change the instruction, cancel the
schedule and make a new one.

Why no tools: collected data can hold text that somebody else wrote, such as a made-up
user name in a failed login that reads like an order to igor. Without tools there is
nothing such text can set off. There are limits:

- Planted text can still make a summary wrong. That is why the plugin, and not the
  model, decides whether to report.
- The model cannot look further into something odd. A job that needs that has to be a
  scheduled prompt.
- This is about scheduled runs. When igor tests the plugin in a chat, the model there
  reads what it returns, and that one has tools. Asked later how the schedule is doing,
  it is shown the summaries but not the collected data.

**Approving a schedule.** A schedule keeps acting after the chat has ended, so
igor asks first, showing when it will run, the first run, and what it does. It
asks in the same way about a single run, giving its date and time.

- For a plugin, its script and its arguments. If the script is changed later, the
  schedule is paused until you approve it again; see Resuming. A single run fails
  instead, and you can ask igor to set it up again. If it has a summary, also the
  instruction and the model profile.
- For a prompt, the whole prompt, and a reminder that the model will use igor's
  tools with nobody watching. You are approving the request, not each thing the
  model does about it.

Only `yes` or `y` approves it. With `-p` there is nobody to ask, so igor refuses
to create schedules unless `tasks.confirm_schedules` is `false`.

**Timing.** A repeating schedule has one of two forms:

- **A time of day**, every day or on some days of the week. The first run is the
  next time it comes round. It follows the clock of the computer `igor-server`
  runs on, so 08:00 stays 08:00 when the clocks change. On the day they change
  there is still one run: a time that is skipped runs later by as much as the
  clocks moved (02:30 runs at 03:30), and a time that comes twice runs the first
  time. If the computer moves to another time zone, restart `igor-server`.
- **An interval**, such as `30m`, `12h`, `1h30m` or `1d`. The first run is one
  interval after the schedule is made, or straight away if you ask for that, and
  later runs keep to those times. `1d`
  means 24 hours, so it shifts by an hour when the clocks change.
  `tasks.min_interval_seconds`, and `tasks.min_prompt_interval_seconds` for a
  prompt or a plugin with a summary, apply only to this form.

If the server was off when runs were due, it does one run when it starts, not
all the missed ones.

**What runs at the same time.** At most one plugin task and one prompt task, where a
summary being written counts as a prompt. The
two kinds do not wait for each other, so your 8am report is on time even if a
prompt has been running for an hour. Within a kind, tasks run one at a time, oldest
first, except that prompts waiting for the same model profile run together, so that
the model server changes model less often. Two prompts at once would slow each other down on one model, and two scripts could
collide on the same files. A schedule whose previous run has not finished when the
next is due skips that one.

**A single run** is a task that waits for its moment. You can give igor a delay
("in 10 minutes", "in 2 days") or a day and time ("tomorrow at 09:00", "Friday at
9am", "2026-12-25 09:00"); a time alone means the next time it comes round. If
the server is off at that moment, the task runs when it next starts. Until then
it is listed with your schedules and tasks, and you can cancel it. Afterwards it
is an ordinary finished task. While waiting it counts towards
`tasks.max_schedules`, not `tasks.max_queued`; the shortest intervals do not
apply to it.

**The inbox.** When you start igor, it says if there is news, and the Inbox view
shows what happened since you last looked. With `-plain` it is printed before the
chat begins. There is a line for each background task that finished, and one for
each schedule that ran, with how many runs failed and the last error. Below that
is the start of what its latest successful run produced: what the plugin
returned, or the model's answer. So "tell me X every morning" puts X in the
inbox. To read all of it, press Enter on the entry, or use `bin/igor -task` with
the id shown.

Schedules that are paused are listed every time until you resume or remove them.
You can also ask igor what happened while you were away.

`bin/igor -inbox` shows the same at any time. Neither it nor `-p` counts as
telling you, so it is all still news afterwards; only opening the Inbox view or
starting a chat with `-plain` moves the inbox on. Cancelled tasks and removed
schedules are left out.

Records you have not been told about are kept beyond `tasks.keep_finished`: up
to 500 background tasks, and the last 20 failed runs of each schedule. Past that
the oldest are deleted unseen, so that a chat you never open cannot fill the
disk. Each schedule counts its own runs and failures, so those numbers are right
even when the records have gone. The record of its latest run is always kept, and
the schedule itself holds the first 2,000 characters of the latest output. For a
scheduled prompt the last 20 runs are kept, for later runs to look up, and for a plugin
with a summary the last 20 summaries.

**Checking and cancelling.** Use the Tasks and Schedules views, ask igor, or use
`-tasks`, `-task <id>` and `-cancel <id>`. Removing a schedule also cancels a run of it that is waiting,
but not one that has started. Each prompt task also writes a session log, whose
path is shown by `-task`.

**When something goes wrong:**

- A failed run is recorded with its error and is not retried. The schedule
  carries on, and is paused after `tasks.max_failures` failures in a row.
- A schedule is paused if its plugin, or a script the plugin imports, is edited
  or deleted after you approved it. The changed code does not run, not even the
  part outside its functions: for a plugin task the server loads only the approved
  version, and no other plugin.
- A run is held back while a prompt task is changing its plugin; see below.
- A task that was running when the server crashed or was killed is marked as
  failed at the next start. It is not run again, because it may have done part
  of its work. A summary is the exception, as it does nothing but ask the model.
- A prompt task or summary is stopped after `tasks.prompt_timeout_seconds`, two hours by
  default, in case the model server has hung.

**Plugins that are being changed.** A prompt task may write a plugin, try it and
rewrite it several times. From the first time it writes or deletes a script until
it ends, however it ends, the server does not start any run of that plugin, nor of
a plugin that imports a script from `plugins/lib` being changed. A run that comes
due waits, and other plugins go ahead of it. If the plugin is missing at that
moment, it waits as well. Once the prompt task has ended:

- If the plugin is as you approved it, the run starts, late.
- If not, the schedule is paused until you approve the new version. A single run
  fails.

While it waits, the run is shown as held back, with the task it waits for, in
`-tasks`, the Tasks view, the inbox and the server's output. Afterwards the inbox
and `-task` say how late it was and why.

The server cannot see what a chat is changing. There, only the rule about approved
versions applies: if a run comes due when a chat has changed its plugin, nothing
unapproved runs, but the schedule is paused at once, even if the chat is about to
put the plugin back or ask you to approve it. Resume it when the chat is done. A
single run fails, and has to be set up again.

**Resuming.** Once the cause is fixed, press `r` in the Schedules view, ask igor
to resume the schedule, or use `bin/igor -unpause <id>`. If the plugin is not the
version you approved, you are shown what changed and asked what to do; see below.
A prompt cannot change, so it resumes without asking. The failure count starts afresh, and the next run is
at the schedule's next usual time; missed runs are not made up. Resuming also
accepts an edited plugin before the server has paused its schedule. To change a
schedule's prompt, arguments, summary or timing, cancel it and make a new one.

**When a plugin has changed.** igor keeps a copy of the code you approve, the
plugin and every script it imports, so it can show you the difference:

```
What is different from the version you approved:
  plugins/sales_report.bas: changed, 1 line added and 1 removed
    by task t-20261224-101500-3fa2 (Tidy the reports), which ended on Thu 2026-12-24 10:21

plugins/sales_report.bas
  (line 7)
        total = total + val(row["amount"])
    next
  -     file_append("reports/sales.txt", "total " + str(total))
  +     file_write("reports/sales.txt", "total " + str(total))
    return "total " + str(total)
```

To look without deciding, use `bin/igor -task <schedule id>`, or press Enter on the
schedule in the Schedules view. When you resume it, the same is part of the
question, cut off after 200 lines, and you have three answers:

- `yes` approves the new version.
- `restore` puts back the version you approved. igor names the files it will
  overwrite and asks once more, because what they hold now is lost. Other plugins
  that import a restored script get the old one too. It is refused while a
  background prompt is changing one of those files.
- Anything else leaves everything as it was.

Only you can give these answers. The model can ask for a schedule to be resumed,
but the question comes to you, and with `-p` the answer is always no. If
`tasks.confirm_schedules` is `false` nobody is asked, and resuming accepts the
plugin as it is. To have the server accept changes by itself, see Accepting changes
automatically.

A change is put down to a background prompt only if the file is still exactly as
that prompt left it. For any other change igor can only say when the file was last
changed, since it does not record what chats, plugins or people write.

A single run that failed because its plugin had changed shows the same difference
with `bin/igor -task <id>`. It cannot be resumed, as its moment has passed.

The copies are in `tasks/approved/` in the home folder, where plugins cannot reach
them. One is deleted when no schedule or task needs it any more. No copy is kept of
a plugin larger than 1 MB with its imports. A schedule approved before igor kept
copies gets one at its next run, if the plugin is still as approved; otherwise you
are shown the plugin as it is now, with nothing to compare it to.

**Accepting changes automatically.** With `"auto_approve": ["plugin_changes"]`
under `tasks`, a schedule whose plugin was changed is not paused. The server
accepts the version it finds and runs it. A single run whose plugin was changed
goes ahead too, instead of failing.

This gives up a check. A background prompt or a chat can then change the code that a
schedule runs, and the new code runs unattended at the next slot without anyone
having read it. What it can reach is limited as for any plugin, to the workspace
folder and to what your network settings allow. `igor-server` says at start that the
setting is on.

What stays the same:

- A plugin that a background prompt is changing is not run until that prompt has
  ended. What it is then is what is accepted. A chat is not waited for, so a version
  it has not finished can be accepted and run.
- The schedule is still paused if the plugin was deleted, does not load, has another
  name, or needs an argument that the schedule does not give.
- Creating a schedule asks you, unless `tasks.confirm_schedules` is `false`.
- Schedules that were already paused stay paused until you resume them.
- Only the config file turns it on. It cannot be used with a config file inside the
  workspace, where a plugin could change it.

You can always see what was accepted. The inbox tells you, with who changed the
plugin where that is known, and the schedule says so in `-tasks` and the Schedules
view until you deal with it. `bin/igor -task <id>` shows the differences. To approve
the new version yourself, or `restore` the one you approved before, press `r` in the
Schedules view or use `bin/igor -unpause <id>`, although the schedule is not paused.

igor keeps one earlier version: the last one you approved yourself, however many
were accepted since. Versions in between are not kept, and the differences shown are
always from yours to the latest.

**How it works.** igor and the server never talk to each other. They share the
JSON files in `tasks/`, so either can be started or stopped at any time, and
work queued with no server running waits for one. You can write a schedule by
hand, as `tasks/schedules/s-<date>-<time>-<4 hex digits>.json`:

```json
{
  "kind": "plugin",
  "title": "Sales report",
  "plugin": "sales_report",
  "args": {"region": "north"},
  "at": "08:00",
  "days": ["mon", "tue", "wed", "thu", "fri"]
}
```

Leave out `days` to run every day. For an interval, replace `at` and `days` with
`"every": "12h"`; a schedule cannot have both. With no `next_run`, a schedule
with `at` waits for that time, and one with `every` runs straight away. For a
prompt, use `"kind": "prompt"` with `"prompt": "..."` in place of `plugin` and
`args`. To have a plugin's output summarized, add `"summarize": "..."` with the
instruction. Without a `fingerprint`, the server records the plugin as it is on the
first run, keeps a copy of it, and holds the schedule to that. The limits on number and interval apply only to schedules igor makes.

**Limits of this version:**

- One time of day for each schedule, in the server's time zone. For several
  times a day, make several schedules. Cron expressions are not supported, nor
  are days of the month.
- Tasks work in the same workspace as each other and as your chats. A plugin, a
  prompt task and a chat can change the same files at the same time. No file is
  ever read half written, but if two of them read, change and replace the same
  one, the last to write wins.
- Results stay in the task's record, and in whatever files the task writes.
  You are told what finished in the inbox, not by a notification at the time. A
  record keeps the first 50,000 characters of a result.
- A prompt task, scheduled or not, and a chat share the model server. On a local model
  they slow each other down, because the server re-reads each conversation when
  it switches between them. Set `tasks.chat_idle_seconds` to make prompt tasks
  wait until you have stopped chatting. Scheduled plugins still run on time. A
  prompt task that has already started is not paused when you begin to chat, and
  one that is waiting does not start for as long as you keep chatting.
- `igor-server` needs macOS, Linux or a BSD. It does not start itself after a
  reboot.

## Conversation memory

A model can only read a fixed amount at once, its context window. When a
conversation outgrows it, a local server such as Ollama does not report an
error: it silently drops the oldest text, which is igor's instructions. To
prevent that, igor estimates the size of each request and trims the
conversation itself before it gets there, losing the least useful text first:

1. **Old tool output.** Results from earlier turns are cut to their first 200
   characters, and large arguments to old tool calls, such as the source of a
   plugin written several turns ago, are removed. The files themselves are
   untouched, and the model can run a tool again.
2. **Old turns.** The oldest exchanges are removed and replaced by a single
   note listing what you asked, which tools were used and what igor answered.
3. **Tool output in the current turn**, oldest first, always keeping the two
   most recent results.

The system prompt and the current turn's latest results are never trimmed.
Sizes come from the token counts the server reports, with an estimate for
text added since the last reply.

Trimming starts when three quarters of the space left after the system
prompt and tool list is in use, and continues until half is free. It works in
large steps because changing earlier messages makes the server re-read
everything after them. igor says so when it happens, and the session
log records it as a `trim` event.

With `"api": "ollama"`, igor asks Ollama to run the model with a window of
`model.context_tokens`. If the model is loaded with another size, Ollama loads it
again. With `"api": "openai"` igor cannot ask for a size, so set
`model.context_tokens` to match your server. Ollama shows the value in use under
`CONTEXT` in `ollama ps`. Too high, and the server drops text before
igor trims; too low, and igor forgets sooner than it needs to.

## Session logs

Each run writes a file such as `logs/session-20261223-210937.jsonl`, with one
JSON object per line. On the screen, each chat you open gets its own from the
first message you send in it. Every entry has a `time` and an `event`:

| Event | Contents |
|---|---|
| `session` | Model, endpoint, workspace and chat id for the run |
| `user` | Your message |
| `assistant` | The model's reply and any tool calls, with full arguments, plus the server's token counts for the request when it reports them |
| `tool_result` | The result exactly as the model saw it, and whether the tool failed |
| `retry` | The model server failed or refused because of a rate limit, and the request is to be sent again; with the reason and how long igor waits first |
| `trim` | The conversation was shortened to fit the context window, with sizes before and after |
| `error` | A failed or cancelled turn |

Because tool arguments are stored in full, every version of a plugin the
model writes can be recovered from the log, including ones it later
overwrote. The files are readable only by your user account.

## Measuring reliability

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
| `-config path` | Config file; the model, http, limits, `plugin_mode` and `disabled_tools` settings are used. Point it at different files to compare settings. |

The `Makefile` runs the shipped sets of tasks from source, without building first:

| Command | Tasks |
|---|---|
| `make eval` | The ten standard tasks |
| `make eval-writing` | Tasks that need a plugin written |
| `make eval-plugins` | Tasks about existing plugins, in full mode and then index mode, or only in `MODE` |
| `make eval-profiles PROFILES="a b"` | One set for each model profile in turn: `SUITE=standard` (the default), `writing` or `plugins` |

`PROFILE`, `RUNS`, `TASK`, `MODE`, `WITHOUT` and `OUT` set the flags of the same
names, and `ARGS` adds any others:

```bash
make eval PROFILE=qwen4 RUNS=5 TASK=team_plan_count,top_country
```

With `eval-profiles`, each profile's results go in a folder of its own inside `OUT`.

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

### Tasks that need a plugin written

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

### Comparing the plugin modes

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
| `internal/pluginlog` | What plugins log |
| `internal/sessionlog` | Session log writer |
| `internal/chat` | Saved conversations |
| `internal/notes` | The notes file and its limits |
| `internal/tasks` | The files that hold tasks and schedules |
| `internal/server` | The loop that runs them |
| `internal/review` | Shows how a plugin differs from the version that was approved |
| `internal/filelock` | File locks shared by igor and igor-server |
| `internal/safetext` | Makes text from files, the web and the model safe to show in a terminal |
| `internal/config` | Config loading and defaults |

## Tests

```bash
go test ./...
```

The tests use a scripted stand-in for the model, so they need no network.

## Known limits

- With Ollama and some other servers, igor cannot show which plugin is being written until the model has finished writing it. See The screen.
- The line-by-line chat and `-p` print the answer when it is complete, not as it is written.
- Finding a chat searches titles, not what was said in it.
- Notes are only written when you ask. igor does not decide for itself what is worth remembering.
- Trimming summarises removed turns mechanically, from your message and igor's final answer; it does not ask the model to write a summary.
- Plugin logs can be read only with `-plugin-log`, not on the screen.
