# TODO

## igor-server

The first version is done: `igor-server` runs background prompts, and plugins or prompts at a set time, once or again and again; the chat can create, list, inspect and cancel them. See "Background tasks and schedules" in the README.

Deliberately left for later:

- More kinds of timing. A schedule has an interval or one time of day, optionally on some days of the week. Still open: cron expressions, days of the month, several times a day in one schedule, and time zones other than the server's
- Making sure a scheduled prompt looks at its earlier runs when it should. It has a tool for that, `previous_runs`, which the model has to think of calling. If it often does not, make the call for it at the start of each run, still as a tool result
- Triggered tasks: responding on Discord, acting as a Slack bot, and similar. They need secrets handling and permissions per trigger first
- A workspace per task, or locking within the shared one. Tasks run one at a time, but an interactive chat can change the same files while one runs
- Delivering news outside the terminal, such as a desktop notification, an email or a channel. The inbox shows news on the screen or with `-inbox`, so nothing reaches a user who is not looking
- More coordination over the single model server. `tasks.chat_idle_seconds` can hold prompt tasks until chats go quiet, but a task that has already started is not paused when a chat begins. Measure how much the two slow each other down before going further
- Retrying a failed run, or handing the error to the model to fix
- Starting the server at login, and support for Windows, which needs file locking

## Foundations these depend on

- ~~Conversation memory limits~~ done: old tool output is cut, then old turns are folded into a summary note. Possible follow-up: have the model write the summary of removed turns.
- ~~Persistence~~ done: chats are saved after every turn and resumed with `-resume` or `-chat <id>`; notes are saved only when the user asks, through the remember and forget tools. Everything lives in one home folder.
- Secrets: let a plugin use an API key or bot token without it being readable from the workspace

## Open design questions

- Decided: there are two kinds of task, a full agent run (a prompt, the model decides what to do) and a direct plugin call (no model). Recurring work should be a direct plugin call wherever a script can do it; a prompt can be scheduled for the rest. Still open: whether a third kind is wanted, a script that runs unattended and calls the model only for one step, such as wording a summary of the data it gathered.
- Workspaces (one shared workspace for now): sharing needs locking so two tasks cannot overwrite each other; one per task needs a way to share results.
- Where results go (today the task record and any files the task writes): a file, or a reply on the channel that triggered the task. The inbox tells the user that something finished, with one line of a background task's result and the first few lines of a schedule's latest output.
- Permissions per trigger: messages from Discord or Slack are untrusted input. Decide which tools a triggered task may use, and whether it may write plugins or schedule further tasks.
- Decided: the config limits the number of schedules and the minimum interval, and igor asks the user before creating a schedule unless told not to.
- One model server: background prompts can be made to wait for a quiet chat (off by default). Still open: pausing one between steps when a chat starts.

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

## The screen

The first version of the full-screen interface is done. Left for later:

- Mouse support: scrolling with the wheel and clicking a view. Many terminals send the wheel as Up and Down, which goes through earlier messages in the Chat view
- Searching what was said in saved chats, not only their titles, and renaming a chat
- ~~Showing what the model says alongside a tool call~~ done, in both kinds of chat
- Copying an answer to the clipboard, and opening a session log from the Tasks view
- Fuller Markdown, such as tables that line up. The renderer that was tried drops text that looks like HTML
- Keeping the history of typed messages from one chat to the next
- Suspending igor with Ctrl-Z

## Smaller items

- Random numbers in plugins: the model wrote `rnd` without parentheses, got "undefined variable", wrongly concluded that random numbers were unavailable and worked around it with the clock. Show the call as `rnd()` in the language notes, or make the error suggest it
- ~~Switching chats from inside a running session~~ done: the full-screen interface. See "The screen" in the README
- ~~Line editing and history~~ done, on the screen. The line-by-line chat has neither
- ~~Streaming replies~~ done, on the screen: the answer as it is written, the current step and, with Ctrl-R, the model's thinking. The line-by-line chat streams only the thinking, with `-thinking`. Still open: naming the plugin while it is being written on servers that send a tool call only when it is complete, as Ollama does
- Let igor save notes on its own initiative, once there is a way to review them (today notes are only written when the user asks)
