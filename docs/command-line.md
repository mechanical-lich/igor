---
title: The command line
parent: Using igor
nav_order: 1
description: Every flag of igor and igor-server.
---

# The command line

## igor

| Command | What it does |
|---|---|
| `bin/igor` | Open igor on a new chat, using the whole terminal. See [The screen](screen.md). |
| `bin/igor -plain` | Chat line by line instead. Ctrl-C stops the current turn, Ctrl-D quits. |
| `bin/igor -p "..."` | Run one prompt, print the answer and exit. |
| `bin/igor -profile <name>` | Use another model profile. Works with the other flags. See [Model profiles](model-profiles.md). |
| `bin/igor -task <id> -set-profile <name>` | Have a prompt run on another model profile from now on. |
| `bin/igor -profiles` | List the model profiles in the config, and warn about a `reasoning_effort` that a model on Ollama does not accept. See [Thinking levels](model-profiles.md#thinking-levels). |
| `bin/igor -role <name>` | Use igor in a role. Works with every kind of chat, with `-p`, and with `-resume` and `-chat`, where it changes the role of the saved chat. See [Roles](roles.md). |
| `bin/igor -roles` | List the roles, with what each can use, and warn about plugins that are not there. |
| `bin/igor -role <name> -show` | Print the instructions and the names of the tools that the model gets in a role. Without `-role`, those of `igor`. |
| `bin/igor -tools` | List the loaded tools, the [reply plugins](answering-messages.md#the-reply-plugin) and any plugins that failed to load. With `-role`, only those of the role. |
| `bin/igor -libraries` | List the libraries in the workspace, with their versions, the plugins that use them and any problems. See [Libraries](libraries.md). |
| `bin/igor -install <name>` | Install a plugin or library: a name, `<source>/<name>`, an `https` address or a folder, after showing you what it is. With `-replace`, also over what is there. See [Installing plugins](installing.md). |
| `bin/igor -installed` | List what was installed, from where, and what has been changed since. |
| `bin/igor -update` | List what there is a newer version of. With a name after it, show what is different and update that. |
| `bin/igor -uninstall <name>` | Remove something that was installed. With `-with-libraries`, also the libraries nothing else needs. |
| `bin/igor -sources` | Read the lists of all sources and show what they have. |
| `bin/igor -add-source <name> <address>` | Add a source to the config. |
| `bin/igor -remove-source <name>` | Take one out again. |
| `bin/igor -index [folder]` | Write the `index.json` of a repository of plugins. With `-check`, only see whether it fits. See [Publishing plugins](publishing.md). |
| `bin/igor -commands` | List the commands in the config, with their parameters and any warnings. See [Commands](commands.md). |
| `bin/igor -resume` | Continue the most recent saved chat. |
| `bin/igor -chats` | List saved chats with their ids. |
| `bin/igor -chat <id>` | Continue a specific saved chat. |
| `bin/igor -delete-chat <id>` | Delete a saved chat and its session logs, without asking first. |
| `bin/igor -conversations` | List the conversations with people who [write to igor](answering-messages.md) through a thread, with the rule that each goes by. They are not among the saved chats. |
| `bin/igor -conversation <id>` | Show what was said in one. |
| `bin/igor -delete-conversation <id>` | Delete one with its session logs and the records of its tasks, without asking first. |
| `bin/igor -tasks` | List schedules, [threads](threads.md) and recent background tasks. |
| `bin/igor -task <id>` | Show one task or schedule in full, with its result or error. For a thread, give its name. |
| `bin/igor -start-thread <name>` | Start a thread in the config, after showing you its plugin if that is new or was changed. See [Threads](threads.md). |
| `bin/igor -stop-thread <name>` | Stop one until you start it again. |
| `bin/igor -inbox` | Show what has happened since you were last told, and any paused schedules. |
| `bin/igor -cancel <id>` | Cancel a task, or remove a schedule. |
| `bin/igor -unpause <id>` | Resume a paused schedule. |
| `bin/igor -approve <plugin>` | Look at a plugin that uses a secret, and decide whether it may. See [Secrets](secrets.md). |
| `bin/igor -notify-test <name>` | Send a test message to a destination, or through a notification plugin. See [Notifications](notifications.md). |
| `bin/igor -task <id> -set-notify <name>` | Send the results of a schedule or task to this destination, or through this notification plugin, from now on. `none` for nowhere, `default` for what the config says. |
| `bin/igor -task <id> -set-time-limit <time>` | Stop each run of a scheduled plugin after this long from now on, such as `30m`. `default` for what the config says. |
| `bin/igor -plugin-log <plugin>` | Show what a plugin has logged. |
| `bin/igor -thinking` | Show the model's thinking as well. Goes with any kind of chat and with `-p`. |
| `bin/igor -config path` | Use a config file other than `./igor.json`. |

While a turn runs, each step igor takes is shown in words, such as
`-> Writing plugin haiku_writer`, with its result on a `<-` line below. Writing a
plugin again is `Changing plugin haiku_writer`, or `Fixing plugin haiku_writer`
if it had failed to load or run earlier in the turn. Every chat is saved after each turn and can be continued later; see [Chats and notes](chats-and-notes.md).

`-install`, `-update <name>` and `-uninstall` ask before they change anything. With `-yes` they
do not, which is [not possible](installing.md#without-asking) for third-party sources on the web.

`-resume` and `-chat` work with the screen, with `-plain` and with `-p`. The
line-by-line chat is also what you get when input or output is not a terminal,
so piping into igor works, and when `TERM` is `dumb`. It writes the answers to
standard output and everything else to standard error: the steps, what the model
says alongside them and, with `-thinking`, its thinking on lines that start with a
vertical bar. An answer is printed once, when it is complete.

## igor-server

`bin/igor-server` runs [background tasks and schedules](background-work.md). It takes two
flags, `-config path` and `-profile <name>`, which mean the same as for `igor`. When it
starts it warns about every profile whose `reasoning_effort` its model does not accept.

## igor-eval

`bin/igor-eval` measures how reliably a model works with igor. Its flags are in
[Measuring reliability](evaluating.md). One of them, `-unload`, affects others who use
the same Ollama server: it unloads their models as well.
