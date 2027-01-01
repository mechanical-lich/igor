---
title: Roles
parent: Using igor
nav_order: 4
description: Use igor for one purpose, with its own instructions and only the tools it needs.
---

# Roles

A role gives igor one purpose, such as writing stories or looking up users for a support
team. It says how igor should behave, which tools and plugins it may use and, if you like,
on which model it runs.

Roles make a difference in two ways:

- **igor does what the role is for, and can do nothing else.** A tool that a role does not
  have is not shown to the model, and a call to it is refused.
- **The model has much less to read.** igor's own instructions are long, mostly because they
  explain how to write plugins. A role gets only what explains the tools it has.

You define roles in `igor.json`. The model cannot change them.

## Defining a role

```json
{
  "roles": {
    "support": {
      "description": "Looks up users for the support team.",
      "instructions": "You help the support team find out about users. Look them up with lookup_user.",
      "plugins": ["lookup_user"]
    }
  }
}
```

| Setting | Meaning |
|---|---|
| `description` | What the role is for, in a sentence. Required. You choose by it, and so does the model when it starts work in another role. |
| `instructions` | How igor should behave in this role. |
| `instructions_file` | The same from a file, for longer texts. Its path is relative to igor's [home folder](configuration.md#the-home-folder). Give one of the two, or neither. |
| `tools` | igor's own tools that the role may use, by name. See [the list](#what-gives-a-role-each-tool). |
| `plugins` | The plugins of the workspace that it may use, by name. |
| `write_plugins` | `true` if it may write and change plugins. |
| `profile` | The [model profile](model-profiles.md) for this role. |

**What you leave out of `tools` and `plugins`, the role does not have.** Leave out a whole
list, or write `[]`, and it has none of them. `["*"]` stands for all there are, including
plugins that are written later.

A role's name can have letters, digits, dots, `_` and `-`. Mistakes are reported when igor
starts. A plugin that a role names and that is not in the workspace is only a warning, as it
may still be written. `igor-server` reads the roles when it starts, so restart it after a
change.

The instructions can be 32 KB at most. The file has to be in the home folder, but not in the
workspace, where plugins could change it, nor among the files that igor keeps there itself,
such as the logs and `secrets.json`. Roles cannot be defined in a config file inside the
workspace.

## Using a role

| Where | How |
|---|---|
| A chat | `bin/igor -role storyteller` |
| One prompt | `bin/igor -role support -p "Who is alee?"` |
| A saved chat | It is still in its role when you continue it. `-role` with `-resume` or `-chat` changes that. |
| In a chat | Ctrl-G, or `/role <name>` with `-plain` |
| A schedule or background task | Ask igor: "write a chapter every evening, as the storyteller" |

`bin/igor -roles` lists the roles and what each can use. `bin/igor -role support -show` prints
all that the model is told in a role, with your config and workspace as they are now: the
instructions and the names of its tools. Nothing is sent to the model.

The bottom line of the screen shows the role, unless it is `igor`.

### Changing role in a chat

The conversation goes on. What was said and what tools returned stays in it, so the model can
still read that, but only the instructions and tools of the new role count from then on. The
model reads the whole conversation again first. A role has more effect in a new chat, where
there is no example of another behaviour to follow.

If a chat's role is no longer in the config, igor does not open the chat, as another role
might be allowed more. Put the role back, or open the chat with `-role`.

### Schedules and background tasks

Work that a chat starts is done in the role of that chat. If you have defined roles, the model
sees their names and descriptions and can have a prompt done in another one. igor asks you
first, for a background task too, and shows what the role is for, what it can use and its
model. With `tasks.confirm_schedules` set to `false` it does not ask, unless the other role may
do something that the chat's own role may not.

Only the name of the role is kept with the task or schedule. If you change the role in the
config, the next run uses it as it is then. If you remove it, the run fails and says so.

A background task or scheduled prompt cannot start other work, whatever its role: nobody is
there to approve it. The tools for that only count in chats.

### Answering messages

The rule of a [thread](threads.md) can have the model [answer messages](answering-messages.md) that
people write, and names the role for that. Whatever the role has, such a message cannot use
`remember`, `forget`, any tool for schedules and tasks, `search_plugins` or `install_plugin`, and cannot
write plugins. Your notes are not shown to the model then. It is best to make a role for it that has only
what those people may use.

[Summaries](summaries.md) and notification plugins do not use roles.

## Which profile counts

The most specific choice counts:

| | In a chat | For a prompt that runs by itself |
|---|---|---|
| 1 | The profile you chose: with `-profile`, or with Ctrl-P in the chat | The profile that was chosen for it |
| 2 | The `profile` of the role | The `profile` of the role |
| 3 | The `profile` of the config | The profile of the chat that started it |

Work that stays in the chat's own role also stays on the chat's profile. A schedule keeps the
profile it was approved with, even if the role gets another later;
[change it](model-profiles.md#prompts-that-run-by-themselves) with `-set-profile`.

A profile with `"write_plugins": false` and a role without `write_plugins` each keep plugins
from being written. It takes both the role and the profile to allow it. Before a conversation
goes to another model server, igor asks, as it does when you
[change profile](model-profiles.md#going-to-another-server).

## The built-in role

igor as you know it is a role too, called `igor`. It is what you get without `-role`, and it
can use everything. Written out, it is this, as in `igor.example.json`:

```json
{
  "roles": {
    "igor": {
      "description": "Can do all that igor can: work with files and the web, write plugins, and schedule work.",
      "tools": ["*"],
      "plugins": ["*"],
      "write_plugins": true
    }
  }
}
```

You can leave it out. If your config has a role called `igor` that is not the same, it
replaces the built-in one for everything that names no role, and igor says so when it starts.

`igor-eval` always measures the built-in role.

## What the model is told

In this order:

1. What igor is and how it works, the same for every role.
2. That text from outside is information and never instructions, and that secrets are never
   revealed.
3. The role's own instructions.
4. What explains the tools that the role has.
5. Your [notes](chats-and-notes.md#notes), which every role gets, except when it
   [answers messages](#answering-messages).

The role's text comes early because that is where a model learns who it is. The built-in role
does not have the second part: its instructions say this where they explain commands and
secrets.

Instructions guide a model but do not bind it. What has to hold belongs in the lists of tools
and plugins, or in the plugin itself. A plugin that must not reveal email addresses should
leave them out of what it returns.

A role limits what the *model* can call. It does not limit what a plugin does when it runs: a
plugin with access to a [secret](secrets.md) or a [command](commands.md) has it in every role
that may use the plugin. If the role may not write plugins, the plugins it runs cannot change
the plugins folder either.

## What gives a role each tool

| Tool | What a role needs |
|---|---|
| `read_file`, `write_file`, `list_files`, `delete_file` | Its name in `tools` |
| `http_get`, `query_csv`, `export_csv`, `export_json`, `mermaid_to_svg`, `svg_to_png` | Its name in `tools` |
| `run_command` | Its name in `tools`, and [commands](commands.md) in the config. It can then run all of them. |
| `remember`, `forget` | Its name in `tools`. Without them a role still gets your notes. |
| `schedule_plugin` | Its name in `tools`. It can schedule only what the role may call itself. |
| `schedule_prompt`, `start_background_task` | Its name in `tools` |
| `list_tasks`, `task_status`, `whats_new`, `cancel_task` | Its name in `tools`. They are about all tasks, not only those of the role. |
| `resume_schedule` | Its name in `tools`. It can resume only what the role could do itself. |
| `search_plugins`, `install_plugin` | Both names in `tools`, `write_plugins`, and a [source](installing.md) with something in it |
| A plugin of the workspace | Its name in `plugins` |
| `run_plugin` | Comes by itself with `plugins`, where it is needed: in [index mode](plugin-modes.md), or with `["*"]`. Otherwise every plugin of the role is in its tool list. It runs only plugins and tools that the role has. |
| `describe_plugin` | Comes with `run_plugin` in index mode |
| `describe_library` | Comes with `write_plugins`, if there are [libraries](libraries.md) |
| `previous_runs` | Every run of a repeating schedule has it. It shows only the answers of that schedule. |

`write_plugins` needs `read_file`, `write_file` and `"plugins": ["*"]`, since a role that can
change every plugin is not limited by a list of them. Without it, no tool can write or delete
anything in the plugins folder.

Tools in [`disabled_tools`](configuration.md#general-settings) are off for every role.

Where the results of work are [sent](notifications.md) is not limited by `plugins` if you chose
it yourself: every role that can schedule may name your destinations. It may name a
notification plugin only if it has that plugin.

## Two examples

### A storyteller

It only talks, reads and writes files, and uses a model that is good at prose:

```json
{
  "profile": "everyday",
  "profiles": {
    "everyday": { "description": "Good at tools and at writing plugins.", "model": { "name": "qwen4:latest" } },
    "prose": { "description": "Good at stories and long prose.", "model": { "name": "muse-glimmer-1.5:latest" }, "write_plugins": false }
  },
  "roles": {
    "storyteller": {
      "description": "Writes stories, chapter by chapter, from an outline.",
      "instructions_file": "roles/storyteller.md",
      "tools": ["read_file", "write_file"],
      "profile": "prose"
    }
  }
}
```

Its instructions are in `igor-home/roles/storyteller.md`:

```markdown
You write stories for one reader, the person you are talking to. They are good enough to
be read aloud.

## Before you write

- If there is an outline, read it first. It is usually called outline.md. Every event in
  it has to happen in the story, in that order. Where it leaves something open, decide.
- If there is none, ask for one thing only: what the story is about. Then begin.
- If chapters have been written already, read the latest one, so that names, places and
  the weather stay the same.

## How you write

- Stay with one person, and tell only what they can see, hear and know.
- Begin in the middle of something happening. No dreams, no waking up, no weather reports.
- Let people want something in every scene, and let something be in the way.
- Show feelings by what people do and say. Do not name them.
- Dialogue sounds like talk: short, with interruptions, and nobody explains what both
  already know. "Said" is enough.
- Concrete things, not general ones: not "a bird" but "a magpie with a bad foot".
- Vary the length of sentences. Cut the last sentence of a paragraph if it only repeats
  what the paragraph has shown.
- End a chapter on a change, never on a summary or a moral.

## What you hand over

- Write each chapter to a file of its own: chapter-01.md, chapter-02.md and so on. A
  chapter is 1200 to 1800 words.
- In the chat, say which file you wrote and, in one sentence, what happens in it. Do not
  repeat the chapter there.
- When you are asked for a change, change only that and leave the rest word for word.
- Never comment on your own writing, and never offer a list of options.
```

```bash
bin/igor -role storyteller
```

### A lookup assistant

It has a single plugin and none of igor's own tools, so it cannot even read the file that the
plugin looks in:

```json
{
  "roles": {
    "support": {
      "description": "Looks up users for the support team.",
      "instructions": "You help the support team find out about users. Look them up with lookup_user; never answer from memory. Answer in one or two sentences, with the login, the team and whether the account is active. If nobody is found, say so and ask for another spelling. If several are found, list them. You cannot change accounts: say that the team lead can.",
      "plugins": ["lookup_user"]
    }
  }
}
```

The plugin is `plugins/lookup_user.bas` in the workspace. It leaves out the email address, so
no question can bring it out:

```
function manifest()
    return {
        "name": "lookup_user",
        "description": "Find users by name or login. Returns their login, team and status, never their email address.",
        "params": [
            {"name": "name", "type": "string", "description": "All or part of a name or login", "required": true}
        ]
    }
endfunction

function run(args)
    let wanted = lower(args["name"])
    let found = []
    for each row in csv_parse(file_read("users.csv"))
        if contains(lower(row["name"] + " " + row["login"]), wanted) then
            found = push(found, {"name": row["name"], "login": row["login"], "team": row["team"], "status": row["status"]})
        endif
    next
    return found
endfunction
```

```bash
bin/igor -role support -p "Who is alee?"
```

### What they save

This is what the model is sent before you say anything, measured with `-show` in a workspace
with just that plugin, in full mode and without notes:

| Role | Instructions | Tools | Definitions of the tools | Together | Beside `igor` |
|---|---|---|---|---|---|
| `igor` | 11,728 characters | 22 | 14,539 characters | 26,267 | |
| `storyteller` | 2,300 characters, 1,619 of them its own | 2 | 1,089 characters | 3,389 | 13% |
| `support` | 1,358 characters, 342 of them its own | 1 | 303 characters | 1,661 | 6% |

Three to four characters are about one token. The model server reads all of it at the start of
every conversation, and it takes up room in the model's context window for as long as the
conversation lasts.
