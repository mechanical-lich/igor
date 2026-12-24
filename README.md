# igor

igor is a small agent harness. It connects a chat model to a set of tools, and
every tool is a plugin written in [Mechanical Basic](https://github.com/mechanical-lich/mechanical-basic).
Plugins can only touch one folder on disk, the workspace, and the model can
write new plugins for itself while it works.

## How it works

1. You send a message.
2. igor sends the conversation and the list of tools to the model.
3. If the model asks for a tool, igor runs that plugin and sends the result back.
4. Steps 2 and 3 repeat until the model answers without asking for a tool.

Plugins never get direct access to the machine. The only things a script can
do are what igor registers into the interpreter: a handful of file and HTTP
functions, each of which enforces the sandbox rules in Go.

## Setup

Requires Go 1.25 or newer and an OpenAI-compatible chat endpoint such as
[Ollama](https://ollama.com), LM Studio or a hosted provider. The model needs
to support tool calling.

```bash
go build -o igor ./cmd/igor
cp igor.example.json igor.json
```

Edit `igor.json` to point at your model, then run `./igor`.

> `go.mod` currently has a `replace` line pointing at `../mechanical-basic`, so
> a checkout of that repository is expected beside this one.

## Usage

| Command | What it does |
|---|---|
| `./igor` | Start an interactive chat. Ctrl-C stops the current turn, Ctrl-D quits. |
| `./igor -p "..."` | Run one prompt, print the answer and exit. |
| `./igor -tools` | List the loaded tools and any plugins that failed to load. |
| `./igor -config path` | Use a config file other than `./igor.json`. |

While a turn runs, each tool call and its result are printed as `->` and `<-`
lines. The conversation is kept for the length of the session and is not
restored on the next run.

## Configuration

All settings are optional; anything left out uses the default shown. Relative
paths are resolved from the folder containing the config file.

```json
{
  "workspace": "./workspace",
  "log_dir": "./logs",
  "model": {
    "base_url": "http://localhost:11434/v1",
    "name": "qwen2.5-coder",
    "api_key_env": "IGOR_API_KEY"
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
    "max_tool_output": 20000,
    "max_file_bytes": 1048576
  }
}
```

| Setting | Meaning |
|---|---|
| `workspace` | The one folder plugins can read and write. Created if missing. |
| `log_dir` | Where session logs go. Must be outside the workspace. `""` turns logging off. |
| `model.base_url` | Base URL of the chat completions API. |
| `model.name` | Model to request. |
| `model.api_key_env` | Name of the environment variable holding the API key, if one is needed. |
| `http.allow_hosts` | Host names plugins may contact. Empty means any public host. |
| `http.allow_private` | Allow loopback, private-network and link-local addresses. |
| `http.timeout_seconds`, `http.max_body_bytes` | Limits on each plugin HTTP request. |
| `limits.max_steps` | Model round trips allowed per message before the turn is stopped. |
| `limits.tool_timeout_seconds` | Wall-clock limit for one tool call. |
| `limits.max_iterations` | Loop iterations a plugin may run in one call. |
| `limits.max_tool_output` | Characters of a tool result passed to the model; the rest is cut off. |
| `limits.max_file_bytes` | Largest file a plugin may read or write. |

## The sandbox

**Files.** Every path a plugin uses is resolved inside the workspace. `..`
cannot climb out, a leading `/` means the workspace root, and symlinks that
point outside the workspace are refused. Error messages do not reveal host
paths.

**Network.** Only `http` and `https` are allowed. By default, requests to
loopback, private-network, link-local and cloud-metadata addresses are
refused. The check is made on the address actually connected to, so it also
covers redirects and host names that resolve to a private address. Set
`allow_hosts` to restrict plugins to specific hosts.

**Runaway scripts.** Each tool call is stopped at the timeout or the
iteration limit, whichever comes first. A script cannot catch either.

**What is not sandboxed.** igor's own connection to the model is not subject
to the network rules. There is no secrets handling yet, so do not put API
keys in the workspace for plugins to read.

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
  parameters. `type` is a JSON schema type and defaults to `string`.
- `run(args)` receives the arguments as a map and returns the result. Strings
  are passed to the model as they are; arrays and maps are sent as JSON.
  Anything the plugin `print`s is included before the return value.

Plugins are rescanned on every step, so a new or edited file takes effect
immediately. If a plugin fails to load, the error, with the offending line, is
reported to the model alongside the result of the tool call that wrote it.

A plugin that loads can still draw a warning. igor checks each new or edited
plugin for a `let` inside a `for` loop that re-declares a variable from the
surrounding code, which silently leaves the outer variable unchanged, and
reports it to the model once, when the file is written.

Shared code goes in `workspace/plugins/lib/<name>.bas` and is loaded with
`import "name"`. Files there are not tools themselves.

### Built-in tools

These are compiled into igor and cannot be replaced by a workspace plugin of
the same name: `read_file`, `write_file`, `list_files`, `delete_file`,
`http_get`.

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
| `http_request(method, url, body, headers)` | `{"status", "body", "headers"}`; `body` and `headers` are optional |

Plus everything in Mechanical Basic's own library: strings, maps, arrays, JSON
and math. See its
[extended language reference](https://github.com/mechanical-lich/mechanical-basic/blob/main/docs/extended-language.md).

## Session logs

Each run writes a file such as `logs/session-20261223-210937.jsonl`, with one
JSON object per line. Every entry has a `time` and an `event`:

| Event | Contents |
|---|---|
| `session` | Model, endpoint and workspace for the run |
| `user` | Your message |
| `assistant` | The model's reply and any tool calls, with full arguments |
| `tool_result` | The result exactly as the model saw it, and whether the tool failed |
| `error` | A failed or cancelled turn |

Because tool arguments are stored in full, every version of a plugin the
model writes can be recovered from the log, including ones it later
overwrote. The files are readable only by your user account.

## Project layout

| Path | Purpose |
|---|---|
| `cmd/igor` | Command-line entry point |
| `internal/agent` | The core loop and the system prompt |
| `internal/llm` | Chat model client |
| `internal/plugin` | Plugin loading and execution; built-in plugins in `builtin/` |
| `internal/sandbox` | File and HTTP functions exposed to plugins |
| `internal/sessionlog` | Session log writer |
| `internal/config` | Config loading and defaults |

## Tests

```bash
go test ./...
```

The agent tests use a scripted stand-in for the model, so they need no network.

## Known limits

- Replies are not streamed; the answer appears when the model finishes.
- Conversations are not saved between runs.
- Editing a file in `plugins/lib` does not reload plugins that import it until the plugin file itself changes.
- No secrets handling for plugins.
