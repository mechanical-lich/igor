---
title: Model profiles
parent: Configuration
nav_order: 1
description: Use several models and switch between them.
---

# Model profiles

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

## Profiles and roles

A profile says which model does the work, and a [role](roles.md) what the work is and which
tools there are for it. Any role can run on any profile. A role can name the `profile` that
suits it, which counts unless a more specific choice was made: `-profile`, Ctrl-P in a chat, or
a profile chosen for a task. See [Which profile counts](roles.md#which-profile-counts).

Both can keep plugins from being written, the profile because its model is not good at it and
the role because that is not its job. If either does, none can be written.

## Thinking levels

Which values of `reasoning_effort` do something depends on the model. On Ollama there are
these kinds:

| The model | What to set |
|---|---|
| Has levels, such as `low`, `medium` and `high` | One of its own levels. Some also accept `"none"`, for no thinking. |
| Can only think or not think | `"none"`, or nothing to let it think. `"low"` does not make it think less: it counts as thinking on. |
| Always thinks | One of its levels if it has any. With `"none"` it thinks at its lowest level. |
| Does not think | Nothing. Ollama may refuse requests that ask for thinking. |

Ollama does not say so when it is given a value the model does not have. It uses the model's
default. So igor asks Ollama what the model accepts and warns you, with what the model does
accept, what igor sends and what Ollama makes of it. You see the warning when a chat starts
or changes to the profile, when `igor-server` starts, in the output of `igor-eval` and in
`bin/igor -profiles`. The last two wait for the answer, for up to 10 seconds, and say so if they could not find
out what the model accepts. A chat does not
wait, so with `-plain` a late warning comes before a later prompt, and with `-p` it can be
missing.

There is nothing to check if the server is not Ollama or `reasoning_effort` is empty. Ollama
can say what a model accepts since version 0.35.0, but does not know it of every model. If a
chat shows no warning, `bin/igor -profiles` tells you whether that is because all is well.
To see its answer yourself, look for `thinking` in:

```bash
curl -s http://localhost:11434/api/show -d '{"model": "qwen4:latest"}'
```

`false` there is igor's `"none"`, and `true` is thinking without a level.

## Changing profile in a chat

Press Ctrl-P to choose another profile, or type `/profile <name>` with
`-plain`; `/profile` alone lists them. The conversation goes on with the new model,
which first reads all of it again. A new chat starts on the config's profile. A saved
chat goes on with the one it last used, unless you give `-profile`.

## Prompts that run by themselves

A background task or scheduled prompt runs on
the profile of the chat that made it, or on that of the [role](roles.md) it was given, and keeps it: starting `igor-server` or a chat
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

## Going to another server

Before a chat, or a prompt you change, moves to a model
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

## If a profile changes in the config

If its server address, `api`, model name or
`extra_body` is not what it was when you approved a scheduled prompt, the schedule is
paused. Resuming it shows what changed and asks. A one-off or background prompt fails
instead. Other settings, such as `temperature` or `keep_alive`, can be changed freely.
If the profile is no longer there, give the prompt another one. With
`"profile_changes"` in `tasks.auto_approve`, changed profiles are accepted without
asking, **even if they lead to another server**, and the inbox tells you.
