# TODO

## igor-server

The first version is done: `igor-server` runs one-off background prompts and recurring plugin schedules, and the chat can create, list, inspect and cancel them. See "Background tasks and schedules" in the README.

Deliberately left for later:

- Time-of-day and cron-style schedules ("every day at 9:00"). Today there are only fixed intervals, and `1d` means 24 hours, so it moves by an hour when the clocks change
- Triggered tasks: responding on Discord, acting as a Slack bot, and similar. They need secrets handling and permissions per trigger first
- A workspace per task, or locking within the shared one. Tasks run one at a time, but an interactive chat can change the same files while one runs
- Delivering results anywhere beyond the task record: an inbox the chat shows, a notification, a channel
- Coordination over the single model server. Two conversations alternating on one local model make it re-read each prompt, so a background prompt task slows an active chat. Interactive use should come first, for example by holding prompt tasks while a chat is active
- Resuming a paused schedule, with approval again if its plugin changed. Today it has to be removed and made again
- Retrying a failed run, or handing the error to the model to fix
- A setting for the time limit on prompt tasks (fixed at two hours), and a limit on how many background tasks can be queued
- Starting the server at login, and support for Windows, which needs file locking

## Foundations these depend on

- ~~Conversation memory limits~~ done: old tool output is cut, then old turns are folded into a summary note. Possible follow-up: have the model write the summary of removed turns.
- ~~Persistence~~ done: chats are saved after every turn and resumed with `-resume` or `-chat <id>`; notes are saved only when the user asks, through the remember and forget tools. Everything lives in one home folder.
- Secrets: let a plugin use an API key or bot token without it being readable from the workspace

## Open design questions

- Decided: there are two kinds of task, a full agent run (a prompt, the model decides what to do) and a direct plugin call (no model). Recurring work should be a direct plugin call wherever a script can do it. Still open: whether a third kind is wanted, a script that runs unattended and calls the model only for one step, such as wording a summary of the data it gathered.
- Workspaces (one shared workspace for now): sharing needs locking so two tasks cannot overwrite each other; one per task needs a way to share results.
- Where results go (today the task record and any files the task writes): a file, a reply on the channel that triggered the task, or an inbox the interactive igor shows.
- Permissions per trigger: messages from Discord or Slack are untrusted input. Decide which tools a triggered task may use, and whether it may write plugins or schedule further tasks.
- Decided: the config limits the number of schedules and the minimum interval, and igor asks the user before creating a schedule unless told not to.
- One model server: a queue, with interactive use taking priority over background work.

## Plugin index

Keep workspace plugins out of the model's tool list, so the prompt stays small and its cached start never changes as plugins accumulate. Today every plugin is sent as a full tool definition (about 100 tokens each) on every turn, and adding one makes the server re-read the whole conversation on the next turn.

- Fixed tool list: built-in tools, `run_plugin`, `remember` and `forget` only
- An index of workspace plugins in the instructions, one line each: name, short description, argument names (about 15 to 20 tokens each)
- Workspace plugins are always called through `run_plugin`
- New plugins keep being announced in the `write_file` result, as now; that is appended to the conversation, so it costs nothing in cache
- A `describe_plugin(name)` tool returning a plugin's full parameter descriptions, for when the index line is not enough
- Measure before making it the default: seed a workspace with 30 or more plugins and compare time and correctness against sending full definitions. Untested risk: the model passing arguments less reliably through `run_plugin` to a plugin from an earlier session that it knows only by its index line
- Built-in tools stay as full tool definitions: they never change during a session, are used constantly, and cost little (the whole fixed prompt is about 2,760 tokens)
- If the built-in set grows past roughly 15 to 20, tier it: a core set as real tools, and specialised ones (such as the conversion tools) listed in the index
- A `disabled_tools` config setting to drop built-ins you never use from the prompt; the registry can already hide them, as `igor-eval -without` does

Ruled out for now: choosing the most relevant plugins per turn, or promoting recently used plugins to real tools. Both change the tool list between turns, which is the cache problem again.

## Scoped notes

Wanted: notes that belong to one chat or one project, not only global ones. Today there is a single `notes.md` in the home folder, and every note is loaded into every new session and every resumed chat.

- Three scopes: global (as now), per project, and per chat
- A per-chat note is stored with the chat and loaded only when that chat is resumed
- A per-project note needs a definition of "project" first: a named group of chats, possibly with its own workspace folder. Chats would then be started in, or assigned to, a project
- `remember` needs a way to say which scope a note is for, and a sensible default when the user does not say
- `forget` and the notes listing should show each note's scope
- Decide how scoped notes interact with the size cap, since only the notes in scope are loaded

## Recall on demand

Notes are all loaded into the instructions at the start of every session, which is why the file is capped at 6,000 characters. If notes outgrow that, or searching past chats becomes useful, give the model a tool to search notes and saved chats when it needs something instead of loading everything up front.

## Smaller items

- Switching chats from inside a running session: a terminal UI, or in-chat commands such as `/chats`, `/new` and `/resume <id>`, to start a new chat or open a saved one without restarting igor
- Streaming replies, line editing and history, other in-chat commands
- Let igor save notes on its own initiative, once there is a way to review them (today notes are only written when the user asks)
