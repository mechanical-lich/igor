---
title: Commands
nav_order: 9
description: Let igor run a few programs of your choice, such as a health check over ssh.
---

# Commands

Plugins and the model can only reach the workspace. A command is the one way out of
it: a program with fixed arguments that you define in the config, and that they can run
by its name. Use one to let igor collect data from elsewhere, such as the health or the
logs of a server over `ssh`.

This is not a shell. igor runs exactly the programs you list, and nobody but you can
add one.

```json
{
  "commands": {
    "web1_health": {
      "description": "Load, memory and disk space of the web server",
      "run": ["ssh", "-o", "BatchMode=yes", "igor@web1", "uptime; free -m; df -h /"]
    },
    "web1_log": {
      "description": "The log of one service on the web server, for one day",
      "run": ["ssh", "-o", "BatchMode=yes", "igor@web1",
              "journalctl --no-pager -u {unit} --since={day} -n {lines}"],
      "params": {
        "unit": {"description": "Which service", "choices": ["nginx", "postgresql"]},
        "day": {"description": "Entries from this day on", "type": "date"},
        "lines": {"description": "The most lines to show", "type": "number", "default": 200}
      },
      "timeout_seconds": 45
    },
    "restart_nginx": {
      "description": "Restarts nginx on the web server",
      "run": ["ssh", "-o", "BatchMode=yes", "igor@web1", "sudo systemctl restart nginx"],
      "confirm": true
    }
  }
}
```

To see what you have defined, and any warnings about it:

```bash
bin/igor -commands
```

## Settings

A name may have letters, digits and `_`, and must not be that of a tool of igor's. For
each command:

| Setting | Meaning |
|---|---|
| `description` | What it does. The model goes by this. |
| `run` | The program and its arguments, as a list. The program is a plain name, which igor looks up in `PATH` when it starts, or a full path. It must not be inside the workspace. `{name}` in an argument stands for a parameter; it can be all of the argument or a part of it, but never in the program. |
| `params` | The parameters, by name. Each needs a `description`, and says what it accepts; see below. |
| `timeout_seconds` | How long it may run: 30 by default, 600 at most. In a plugin, the limit for the whole call of the plugin counts as well: `limits.tool_timeout_seconds` in a chat, `tasks.plugin_timeout_seconds` when `igor-server` runs it as a job. The command is stopped with it, and the error says so. |
| `max_output_bytes` | How much of its output is kept: 100,000 by default, 1,048,576 at most. The rest is cut off, with a mark that says so. |
| `confirm` | `true` for a command that changes something. igor then asks you each time, showing exactly what it will run. Such a command cannot be used where nobody can answer: with `-p`, in background work or in a schedule. |
| `env` | Names of environment variables that the program needs besides the usual ones, such as `["PGPASSFILE"]`. |

A parameter accepts exactly one of these kinds of value:

| Setting | Accepts |
|---|---|
| `"choices": ["nginx", "postgresql"]` | One of a list. The safest, and best if the values are known. |
| `"type": "word"` | Letters, digits, `_`, `.` and `-` |
| `"type": "number"` | A number, such as `5` or `2.5` |
| `"type": "date"` | A date as `YYYY-MM-DD` |
| `"pattern": "[a-z]+/[a-z]+"` | Text that matches the [regular expression](https://pkg.go.dev/regexp/syntax) from beginning to end |

With a `default`, the parameter can be left out. Whatever is declared, a value never
starts with `-`, so that it cannot pass for an option (which rules out negative
numbers), has no line breaks or control characters, and is at most 1,000 characters
long. If a value is refused, nothing runs, and the error says what is accepted.

igor does not start if there is a mistake in a command, if its program is not found, or
if the config file is inside the workspace, where a plugin could change it. `igor` and
`igor-server` read the commands when they start, so restart them after a change.
`igor-eval` ignores them.

## How they are used

**By the model.** It is told what commands there are, with their descriptions and
parameters, but not what they run. It has one tool for all of them, `run_command`. Ask
"is web1 all right?" in a chat and it can look. To keep that tool from the model, and
leave commands to plugins, put `"run_command"` in `disabled_tools`. A model that may
write plugins can still use a command through one.

**By plugins,** with `command(name, params)`, which returns the output as text:

```basic
let log = command("web1_log", {"unit": "nginx", "day": today()})
```

The name has to be written out in quotes, in the plugin or in a script it imports, so
that igor can tell which commands a plugin uses by reading it. A command can only be
run while `run` is running, not in `manifest()` or outside the functions.

**Unattended.** The way to have igor watch a server is a plugin that calls a command, on
a schedule with a summary. The plugin decides whether there is anything to report, and
the model that words it has no tools; see
[Collecting, then summarizing](summaries.md#from-a-command).

If a command exits with anything but 0, or runs out of time, the call fails. The error
has the exit status and the beginning of what it wrote to standard error, or to
standard output if there is nothing there. When it succeeds, what it wrote to standard
error is dropped.

## What you approve

Defining a command is your approval of it: igor does not ask again when a plugin or the
model uses it, unless it has `confirm`. A background or scheduled prompt can use it too.

A schedule for a plugin shows which commands the plugin uses and what they run. If you
change anything about one of them later, or remove it, the schedule is paused, and
resuming it shows what is different and asks you. The same happens if `igor-server`
was not restarted and still has the old definition; the reason given for the pause says
so. A single run fails instead.

## What protects you

- **No shell on this computer.** The program gets its arguments as they are, so `$(...)`
  or `;` in a value is only text to it.
- **Little of igor's environment.** The program gets `PATH`, `HOME`, `USER`, `LANG` and
  `SSH_AUTH_SOCK`, if they are set, and what you name in `env`. It does not get your
  API keys.
- **An empty folder.** It runs in a new folder that is deleted afterwards, and not in the
  workspace, where a file that a plugin put there could change what a program does. Give
  full paths in the arguments.
- **Nothing to type.** It has no input and no terminal. A program that wants to ask for a
  password fails instead of waiting.
- **It ends.** When the time is up, or you stop the turn, the program is stopped with
  everything it has started. What it leaves running in the background when it is done
  is stopped as well.
- **Clean output.** Characters that could change your terminal are shown as symbols, and a
  tab becomes four spaces. [Secrets](secrets.md) from `secrets.json` are blanked, in
  errors too. A secret cannot be given to a command as a parameter.

## A remote command is read by a shell

`ssh` joins its arguments and hands them to a shell on the other computer. There,
`nginx; reboot` is two commands. igor cannot prevent that, because it happens after igor
is done. **What a parameter accepts is then the only thing that stops somebody from
running a command of their own on your server.** That somebody could be the author of a
text that the model has read.

So for `ssh`, use `choices`, `word`, `number` or `date`, which are all safe there. A
`pattern` that lets through a space, a quote or one of `` ; & | $ ` ( ) < > `` and the
like is a way in, and igor warns about it when it starts. It is a warning and not an
error, since the same pattern can be harmless for a program that does not use a shell.
The same goes for running `sh -c` with a parameter in it.

## What this does not do

- The program runs as you, with your files and your `ssh` keys. igor decides what is
  started, and cannot limit what it does then. Give igor a key of its own for each
  server, for a user that can do no more than it needs to, and check that a command
  that only looks really only looks.
- The output is text from outside, and a log can hold text that somebody planted. In a
  chat, or in a background prompt, the model that reads it has tools. It is told
  not to follow instructions in it, but that is no guarantee. Only the summary of a
  schedule is made without tools.
- What a command returns is sent to the model server you use, and is kept in chats,
  session logs and task records. Only secrets listed in `secrets.json` are blanked, not
  other passwords that appear in it, nor the values of variables in `env`.
- A plugin can send what a command returns to any host your `http` settings allow.
- `word` accepts `..`. If a value is part of a path, use `choices`.
- The files that a command reads or runs are not part of its definition. If it runs a
  script of yours, a change to that script pauses nothing. Never let it run a script in
  the workspace.
- A program found through `PATH` can be another one for `igor-server` than for `igor`,
  if they were started with different settings. `-commands` shows which it is for
  `igor`. With a full path there is no doubt.
