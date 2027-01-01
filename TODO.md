# TODO

## igor-server

The first version is done: `igor-server` runs background prompts, and plugins or prompts at a set time, once or again and again; the chat can create, list, inspect and cancel them. See [Background work](docs/background-work.md).

Deliberately left for later:

- More kinds of timing. A schedule has an interval or one time of day, optionally on some days of the week. Still open: cron expressions, days of the month, several times a day in one schedule, and time zones other than the server's
- Making sure a scheduled prompt looks at its earlier runs when it should. It has a tool for that, `previous_runs`, which the model has to think of calling. If it often does not, make the call for it at the start of each run, still as a tool result
- Threads: plugins that run without end, and events from plugins (design of 2026-12-31, preferred over polling alone; still being thought about, not agreed in every detail). Today all work runs and finishes. Wanted: work that runs until it is stopped, and a way for a plugin to tell igor that something happened
  - Two separate things. A thread is a plugin that `igor-server` keeps running and that produces events by calling `emit(event)`. A rule in the config says what the events of that thread may do. The plugin produces; the rule decides. There is nothing special called a trigger: answering messages on Discord is a thread whose rule says to ask the model
  - It was first built as "sources", with a form that ran on a timer. Renamed, as a source is already a place to install plugins from. The timer form was dropped: a loop with `wait(30)` does the same, and there is then only one way to run and approve such a plugin. Work at set times is what schedules are for
  - A thread is started by `igor-server`, has no time limit and no limit on loops, and runs in a place of its own, not in the plugin lane, which it would block for ever. If it stops or fails it is started again, with a longer wait each time. It is stopped cleanly with the server. The views show that it is running, since when, when it last emitted and how often it was restarted; `log_write` says what it is doing. It never uses the model itself
  - Only the config can make a plugin a thread, as with commands. It is approved like a schedule, and if its code changes it stops until the new version is approved, which also covers a plugin changed to lie about who sent something
  - What an event may do, three actions: `notify` sends its text to a destination, with no model; `run` calls a named plugin with it, with no model, for something like a `!status` command; `ask` starts a task for the restricted agent described below and sends the answer back through a reply plugin
  - Websockets for plugins: `ws_open`, `ws_read` with a time to wait, `ws_send` and `ws_close`. Waiting for the next message and waiting for the next heartbeat are then one call, so a script needs no timers. Discord's live connection is JSON over a websocket and can be written in BASIC in 100 to 150 lines; no Discord library is needed, only a small websocket package in igor. The host list of a secret has to cover the address of the connection. Seen working with a library in the user's `async-dm`, which also shows the pattern for slow answers: say "working on it" at once, then follow up
  - Against a library in igor or a separate bridge program: the plugin has to be maintained if the protocol changes, reconnecting without losing events is the script's job, and a bug in its loop means missed messages until it is restarted. For it: everything stays a plugin, so such a plugin can be shared on the bookshelf, and Slack's websocket mode works the same way
  - Suggested order, each step useful alone: ~~threads with `emit` and the `notify` and `run` actions, proved with one that watches a file~~ done, see [Threads](docs/threads.md); ~~then websockets, proved with a made-up service that has heartbeats and sessions~~ done, see [Staying connected to a service](docs/threads.md#staying-connected-to-a-service); ~~then the `ask` action~~ done, see [Answering messages](docs/answering-messages.md); then a Discord agent plugin on the bookshelf
  - Found while building the first step, for the later ones:
    - An event waits in a file until it has been dealt with, one at a time for each thread. `ask` can take minutes, so it would hold up the events behind it, and at most 100 wait. The rest are dropped
    - `data` of an event is what a sender, a place and the message to answer can go in. Lists of who and where have to look at those before the event is accepted, so that strangers do not use up `max_per_hour`
    - Stopping a thread ends its script at once, wherever it is. A websocket has to be closed by igor then, as the script gets no chance to
    - What is lost while a thread is stopped, or waits for approval of a changed plugin, is for the plugin to fetch when it starts again. A live connection alone does not do that
    - The state of a thread is written in full with each event it accepts, up to about 100 KB. That is fine for 3,600 an hour, and not for many more
  - Found while building websockets, for `ask` and for a real listener such as one for Discord:
    - Heartbeats cannot be sent when `ws_read` runs out of time, as the sketch had it: on a busy connection it never does. The time that the next one is due has to be kept, and `ws_read` given what is left until then. `timestamp()` counts whole seconds, which is enough for intervals of some seconds and not for shorter ones
    - Discord names the address to resume at itself, and it is not always the same host. So the hosts of a secret can have `*.discord.gg` now. That does not cover `discord.gg` itself, and igor cannot tell a name under which anyone can get a host
    - igor closes with 1012 when a thread is stopped, as 1000 and 1001 end a session with Discord, and then nothing can be resumed after a restart of igor-server. Not tried with the real service
    - A plugin cannot say "do not start me again", as for a token that is not accepted. It is tried `max_restarts` times
    - A failure of the network is for the plugin to deal with: it has to catch the error of `ws_open`, wait longer each time and try again, as the example in the docs does. If it lets the error end it, igor gives up after `max_restarts` times, which takes less than an hour
    - The reply plugin of `ask` can send its answer and the stages with ordinary requests. It need not use the connection, which only the thread itself has
    - The first message of a large Discord server can be larger than 1 MB, which is `http.max_body_bytes`. That closes the connection, and so would the next try. The plugin should ask for no more kinds of event than it needs, and its page should name the setting
    - Binary and compressed messages are not accepted. Neither is needed if the plugin asks for JSON without compression
    - What came in while there was no session that could be resumed is lost, and has to be fetched with requests, if it matters
  - Still to decide: whether a thread may be used for anything but producing events
  - Checked by igor before the model sees anything, from lists in the config and never in a plugin, which the model could edit: allowed senders, allowed places, limits on events in one poll and in an hour, and a record of event ids so that none is answered twice. An empty list means nobody and nowhere
  - What a message may do (decided 2026-12-31, and since roles were built): the `ask` rule names a role, which says how to behave, which tools and plugins may be used and which model answers. It cannot create schedules or background tasks, save notes or install anything, whatever the role has. A plugin that uses a secret has to be approved beforehand
  - The `ask` action, decided on 2026-12-31 and built since (see [Answering messages](docs/answering-messages.md)). Found while building it, and still open:
    - Trying it with a real model and a real service: whether a small model keeps to its role with text that tells it otherwise, and how long answers take on a local server
    - A thread can have a list of rules, the first that matches decides, so one connection can serve several roles. A rule is known by its role, and by its order among those with the same role. A name of its own would let such rules be moved without mixing up their conversations
    - The user's notes are not given to the model for messages, as its answers go to others. Notes for one role would let some be
    - A single request to the model has no time limit. One that hangs in a background prompt holds up messages until that prompt's own limit
    - The conversations are not on the screen. They are listed with `-conversations`
    - What is decided, as it was:
      - Replies: the thread puts what is needed to reply, such as the channel and the id of the message, in the event. igor keeps it with the task and gives it to the reply plugin with the answer, and the model never sees it. In a channel the answer is a reply under the message; in a direct message it is a plain message
      - Memory: one conversation for each direct message, and in a channel one for each message and the replies under it, so that a new mention starts a new one and two people asking different things are not mixed up. A setting on the role or the rule, which can also be none, as suits a lookup. Kept and trimmed as chats are; a new one starts after some hours of quiet, or when asked to start over. Text from the chat service is then kept in igor's home folder, as the user's own chats are
      - When the model is busy: messages of one conversation are answered in the order they came, and conversations take turns. At most about five wait for one thread; beyond that igor answers at once, without the model, that it is busy. Messages go ahead of scheduled prompts and background tasks, behind a turn that is already running, and are not held back because a chat is open at the terminal. A second message for a conversation that is being answered becomes its next turn. A limit for each person, such as ten in an hour, beside the thread's own
      - Showing that it is at work: igor tells the reply plugin of stages and the plugin decides how each looks. Accepted (on Discord, a reaction on the message, at once and before any waiting), the answer, busy and failed (fixed short texts, with the detail of a failure in the inbox and not in the channel), and refused, for a sender or place that is not allowed: by default nothing at all is sent, so that a stranger cannot even tell the bot is there, and a polite refusal can be switched on
      - Left for later: the typing indicator, which has to be renewed while a task runs; a message that is put up at once and replaced by the answer
  - For version 2, and needing a discussion of its own: letting people who talk to igor this way schedule tasks too. Open then: who may, where the approval question goes when the person is not at igor's screen, where the results are sent, and limits for each person
- ~~Named destinations for notifications~~ done: `destinations` in the config, such as `"ops": {"plugin": "discord_notify", "channel": "..."}`, and a job says `"notify": "ops"`. The notifier gets the name and the details as `destination` and `to`. See [Notifications](docs/notifications.md#destinations). Still open:
  - `igor-server` picking up a changed destination without being started again
- Discord, version 1 (decided 2026-12-31), as the first library on the bookshelf and the pattern for Slack and the others. It needs a bot, not only a webhook. In two parts: notifications first, as the `discord` library and `discord_notify`, which only send; and later a separate agent plugin that listens, once the design above is settled:
  - Direct messages from the users in a list. An empty list means nobody. With polling a bot can only read the direct messages of users whose id it has; a live connection has no such limit, but the list stays
  - Mentions in the channels in a list, in servers the bot was added to. An empty list means nowhere, and `"*"` means every channel it can see
  - Sending to a channel or to a person, chosen for each job through a named destination
  - The library offers the same few actions under the same names as later ones will: send, reply, fetch what is new, and later edit and react. Events come back in one agreed shape, so igor's side is written once
  - Left for later: buttons and slash commands, which Discord pushes to the bot; approving from chat; files, which plugins cannot upload yet; waiting when the service says to try again, which plugins cannot do
  - Check each call against Discord's own documentation when building; the design was made from memory of it
- A workspace per task, or locking within the shared one. At most one prompt task and one plugin task run at once, but they and an interactive chat can change the same files. Files are replaced in one step, so none is read half written; what is left is two of them changing the same file, where the last to write wins
- ~~Delivering news outside the terminal to a chat service~~ done, through notification plugins: a schedule or task names a plugin of the user's, and `igor-server` calls it with the outcome of each run. A run with nothing to report sends nothing. See [Notifications](docs/notifications.md). Still open:
  - Desktop notifications, and email. A notification plugin can already run a [command](docs/commands.md), which could cover both without igor supporting each, but nobody has tried it
  - Trying again when a message could not be sent. Today it is tried once, and the inbox says that it failed
  - Changing where results are sent from the views. Today it is `-set-notify`, or a new schedule
- More coordination over the single model server. `tasks.chat_idle_seconds` can hold prompt tasks until chats go quiet, but a task that has already started is not paused when a chat begins. Measure how much the two slow each other down before going further
- Holding back a run while a chat is changing its plugin, as is done while a prompt task is. Today the schedule is paused, which is safe but has to be resumed by hand. It needs a marker from the chat, in the home folder, that goes stale if the chat is killed
- Saying which chat changed a plugin. igor knows which background prompt did, but of anything else only when the file was last changed
- Approving or restoring the plugin of a single run that failed because it had changed. Today it has to be set up again
- Perhaps one setting in place of `tasks.confirm_schedules` and `tasks.auto_approve`. Creating a schedule would be one more kind in the list, but the first is on by default and the second off, so old configs would need translating
- Retrying a failed run, or handing the error to the model to fix
- Starting the server at login, and support for Windows, which needs file locking
- ~~Named commands in the config, such as `server_health` running `ssh` with fixed arguments, so that igor can collect data from outside the workspace without cron jobs and copied files~~ done: `commands` in the config, `run_command` for the model, `command("name")` in plugins, restricted parameters, and `confirm` for those that change something. See [Commands](docs/commands.md). Still open:
  - Trying it with a real model: whether it uses commands well through the one tool, and writes a plugin with a summary for a recurring report on one
  - A log of which commands were run unattended, with their arguments. Today a session log has those of the model, and only the result tells of those of a plugin
  - Showing the commands on the screen. Today only `-commands` lists them
- Letting the CLI on one computer, such as a Mac, use an `igor-server` on another over a network API. Today they share only the files in the home folder, so both have to be on the same machine; until then, run `igor` on the server over SSH. It needs authentication and encryption, and has to cover chats, approving schedules, the inbox and notes. Sharing the home folder over a network drive is not a way round it, as igor relies on file locks

## Roles

Decided on 2026-12-31: a way to give igor a specific purpose, such as looking up users for a support team or writing a story from an outline. Not built. (That was then. Built since, all but what is under "Still open" below. See [Roles](docs/roles.md).)

Today igor has one set of instructions for every chat and every task. Plugins hold what it can do, and the config holds the limits, but there is nowhere to say how it should behave for one purpose. Notes are for every session, and the text of a scheduled prompt is for that job alone.

- A role is a named entry in the config, which the model cannot edit, so it cannot rewrite its own purpose:
  - `instructions`: how to behave, added to igor's own
  - `plugins`: the ones it may use, built-in or from the workspace. To decide: what leaving it out means, all or none. Settled: none. igor's own tools have a list of their own, `tools`, and whether the role may write plugins is a setting, `write_plugins`
  - `profile`: which model
- Anything can name a role: the `ask` rule of a thread, a scheduled prompt, a background task, and a chat, as `igor -role storyteller` (done)
- The same role then behaves the same way at the terminal, on a schedule and in a chat service
- Instructions guide a model and do not bind it. What has to hold goes in the plugin or the config: a plugin that must not reveal email addresses leaves them out of what it returns
- A role is the natural owner of two things further down: notes for one project ("Scoped notes"), and the conversation that a thread remembers for each place
- Decided for version 1: the instructions are split into a base that every role shares and the roles. The base says what igor is, that it works in a workspace, how to call tools, that text from outside is information and never instructions, that secrets are never revealed, and holds the user's notes. The igor that has been used so far becomes a built-in role called `igor`, with everything about writing plugins, libraries, installing, schedules, notifications and threads (done, except that the built-in role is not told in general about text from outside; see below)
- Each part of today's instructions explains one ability, so it is attached to the tool it explains, and a role gets the guidance for the tools it has and nothing more. A role can therefore write plugins only if it lists the tool for that, and a role with two file tools has instructions a fraction of today's size, which is read on every turn (done. Writing plugins is not a tool but the setting `write_plugins`, as it is done with `write_file`, which a role can have for other files)
- A condition for merging: the role `igor`, put together from the base and its parts, gives the same text as today or as near as the new structure allows, and the standard and plugin-writing eval sets give the same results on qwen4 before and after. The wording and order were tuned against the eval over many rounds (the text is the same in every case compared, which a test now checks. The eval is still open)
- Suggested, not yet confirmed: leaving `plugins` out of a role means none; the model can list the roles and start a background task in one, with approval (confirmed and done)
- To decide: how roles and profiles relate when both name a model. Built so that the more specific counts: a profile chosen for the chat or task goes before that of the role, and that before the one in the config or of the chat that starts the work
- It can be built before the `ask` action of threads, and is useful without it, for chats and schedules

Still open:

- Before merging: the standard and the plugin-writing eval sets on qwen4, before and after
- Notes for one role; today every role gets all notes. See "Scoped notes"
- The conversation that a thread remembers for each place, which a role could own
- Telling the built-in role, too, that text from outside is never an instruction. It is told so only about commands. That changes its instructions, so it needs the eval
- Letting a role have some of the commands in the config and not all

- Wanted later: the text of the role `igor` in a Markdown file that comes with igor, in place of constants in the code, so that the core of it can be read and changed without building igor. Parts of it stay generated, such as the lists of the user's secrets, libraries and destinations. To work out then:
  - where the file lives and how igor finds it: a default built into the program, and a copy in the home folder that wins if it is there
  - how the generated parts and the parts that belong to one tool are placed in a file that a person edits, for example by named markers, and what happens if a marker is removed
  - what happens when a new version of igor changes the default and the user has changed theirs: nothing is merged for them, so igor should at least say that the two differ, and `-show` should say which one is in use
  - the wording and order were tuned against the eval, so a changed file is the user's to measure; the file that comes with igor has to give the same text as today, checked by the recorded cases
## Foundations these depend on

- ~~Conversation memory limits~~ done: old tool output is cut, then old turns are folded into a summary note. Possible follow-up: have the model write the summary of removed turns.
- ~~Persistence~~ done: chats are saved after every turn and resumed with `-resume` or `-chat <id>`; notes are saved only when the user asks, through the remember and forget tools. Everything lives in one home folder.
- ~~Secrets: let a plugin use an API key or bot token without it being readable from the workspace~~ done: `secrets.json` in the home folder, `secret("name")` in plugins, approval of each plugin version that uses one, a list of hosts for each secret, and blanking. See [Secrets](docs/secrets.md)
- Keeping secrets more safely (wanted on 2026-12-31, not started). Checked then: no secret, token or personal id is in the history of this repository or of the bookshelf
  - Setting and removing from the command line: `igor -secret-set <name>` asks for the value with typing hidden, so it is never on the screen, in the shell's history or in a command's arguments, and for the hosts; it writes the file readable by the user alone. `-secret-remove`, and `-secrets` to list names, where each comes from and its hosts, never a value. From a terminal only; the model has no tool for it
  - More places a value can come from, beside `value` and `env`: a file holding one value, as systemd credentials and Docker secrets give, and the keychain of the system. With the keychain the secrets file holds only names and hosts, which is encryption at rest on a Mac with no passphrase to look after
  - A secrets file that other users can read should stop igor starting, with the command that puts it right. Today it is a warning
  - Encrypting the file itself comes last, and only if wanted for a machine with no keychain. It guards against backups, synced folders, a copied disk and other users, not against anything running as the user, and it moves the problem to the key: a passphrase typed at start cannot start `igor-server` unattended, and a key in a file is hardly better than a file with tight permissions
  - To know first: whether `igor-server` is to run on a headless Linux machine

## Open design questions

- Decided: there are three kinds of task, a full agent run (a prompt, the model decides what to do), a direct plugin call (no model), and a plugin whose output the model then summarizes, once and without tools. Recurring work should be a direct plugin call wherever a script can do it; a prompt can be scheduled for the rest.
- ~~"Collect, then summarize"~~ done, for jobs such as a daily summary of a server's logs: `summarize` on a plugin schedule. See [Collecting, then summarizing](docs/summaries.md) for how it works, why the model gets no tools and what the limits are. Still open:
  - ~~Named commands as a second kind of collector, for data from outside the workspace~~ done: a plugin calls the command. See [Commands](docs/commands.md)
  - ~~Delivery outside the terminal~~ done for chat services (see above). The plugin's `"notify": false` now answers how a run says that it does not matter
- Workspaces (one shared workspace for now): sharing needs locking so two tasks cannot overwrite each other; one per task needs a way to share results.
- Where results go (today the task record and any files the task writes): a file, or a reply on the channel that triggered the task. The inbox tells the user that something finished, with one line of a background task's result and the first few lines of a schedule's latest output.
- ~~Permissions per trigger~~ decided: see "Trigger plugins" above. A connection lists the plugins its messages may use, and an empty list means reply only
- Decided: the config limits the number of schedules and the minimum interval, and igor asks the user before creating a schedule unless told not to.
- One model server: background prompts can be made to wait for a quiet chat (off by default). Still open: pausing one between steps when a chat starts.

## Libraries and the plugin repository

Design agreed on 2026-12-31. To be built in three pieces, in this order. Pieces 1 and 2 are done, and what they left open is under [Libraries, piece 1](#libraries-piece-1) and [Installing, piece 2](#installing-piece-2).

Two kinds of thing can be shared:

- A library is reusable functions that plugins load with `import`. It extends what igor can use when it writes a script
- A plugin is something igor runs: a tool in a chat, a job, a notifier, later a trigger

**1. Libraries as things in their own right** (done)

- A library has a manifest in a file of its own, not a `manifest()` function, which would clash with the plugin's. It gives the name, a version, what the library is for, its functions with their arguments, and what it needs
- A plugin lists the libraries it needs in its manifest, as `"requires": {"discord": "1.2"}`: at least that version, and the same major version. A plugin whose needs are not met does not load, and the error says what to install
- One version of each library in a workspace. Something that needs another major version is refused, with the plugins that hold it back
- Libraries that you or the model write in `plugins/lib/` have no version and can be required by name alone
- Imported functions share one set of names, so a library's functions start with its name: `discord_send`, not `send`
- The model sees one line for each library in its instructions and reads the functions with a tool, as with the plugin index. Measure what that costs
- A library cannot know the name of your secret, so the plugin passes it: `discord_send("discord_alerts", title, text)`. The library's manifest marks which argument is a secret's name, igor requires a written-out name there, and lists it for approval as it does now
- First use: Discord and Slack become a library each and a notifier of a few lines, in place of the complete plugins in the docs

**2. Installing and updating** (done)

- The official repository is built in: `mechanical-lich/igors-bookshelf`. Others are added in the config, by a short name, or with a command. Only the user adds one
- `igor -install name` looks in the official one first, then the others in order. `source/name` picks one. An address installs from a repository that is not in the config, once: a repository, a plugin's folder in one, or a folder on this computer
- A repository has a folder for each item, under `plugins/` and `libs/`, with the code, its manifest and a README. An `index.json` at the top lists them with versions, needs and a fingerprint of each file. `igor -index` writes it
- igor reads the index and the files over HTTPS and refuses a file that does not match its fingerprint. It does not need `git`. Private repositories are left for later: clone one yourself and install from the folder
- Before anything is copied, igor shows where it comes from, what it needs, and the README and code if asked. Afterwards it says what to add to `secrets.json`. A name that is already taken is refused unless you ask to replace it
- A record in the home folder, outside the workspace, of what was installed from where, at which version and with which fingerprint, so that igor can tell an edited copy from an untouched one
- Updates are never automatic. `igor -update` lists them, shows what is different first, and approval for a secret is asked again because the code has changed
- The model may search the sources in the config and propose an install, which the user approves as they do a schedule. It cannot add a source, install from one that is not in the config, or install when there is nobody to ask

**3. The official repository**

- `igors-bookshelf`, empty so far. To start with: the Discord and Slack libraries and their notifiers, and whichever of the eval plugins are worth publishing
- A check there that the index matches the files

## Plugin index

Built, and off by default: `"plugin_mode": "index"` keeps workspace plugins out of the model's tool list and gives it one line about each instead. See [How the model sees plugins](docs/plugin-modes.md). `disabled_tools` drops built-in tools you never use.

- Measured on qwen4 on 2026-12-27, with 33 plugins: 24 of 24 correct in both modes and no failed plugin calls, at 10 seconds a run in index mode against 8 in full. On the plugin-writing tasks on 2026-12-30, with 34 plugins: 41 of 42 correct in both modes and the same time per run, 41 seconds. Index mode sent a fifth fewer prompt tokens (35,600 a run against 45,000) but used the existing plugins less (5 calls against 14) and wrote more (69 against 56). So it stays off by default: on a local server it saves no time at this size. Still to measure: 100 or more plugins, where full mode's tool list would crowd the context, and a hosted model billed per token. A possible default: switch to the index by itself above some number of plugins
- If the built-in set grows past roughly 15 to 20, tier it: a core set as real tools, and specialised ones (such as the conversion tools) listed in the index
- `disabled_tools` covers the built-in plugins only. The tools for schedules, background tasks and notes are written in Go and always there; a way to leave out the scheduling ones would save more than any single built-in
- Nothing limits how many plugins the index lists. At about 150 characters a line, 100 plugins take some 4,000 tokens

Ruled out for now: choosing the most relevant plugins per turn, or promoting recently used plugins to real tools. Both change the tool list between turns, which is the cache problem again.

## Libraries, piece 1

Done: libraries as things in their own right. A manifest beside the code, versions, `requires`, a check for names that clash, lines and a tool for the model, names of secrets passed to a library, and `-libraries`. Discord and Slack are a library each. See [Libraries](docs/libraries.md). Still open:

- Whether a real model uses a library that fits, and writes a good manifest for one of its own. With only a description on its line, qwen4 wrote the request itself 3 times out of 3 on 2026-12-31. Its functions are now on the line, using it is a rule, and the section about secrets points to it. If that is not enough: a warning when a plugin sends to a secret by hand that a library has a function for
- Showing the libraries on the screen. Today only `-libraries` lists them

## Installing, piece 2

Done: `-index`, `-install`, `-installed`, `-update`, `-uninstall`, sources, and the model's two tools. See [Installing plugins](docs/installing.md) and [Publishing plugins](docs/publishing.md). Still open:

- Trying it against GitHub itself, once igors-bookshelf has something in it, and with a real model: whether it searches before it writes, and what it does after a no
- The model learns of a source only once `igor -sources`, or another of these commands, has read it. igor could look by itself when it starts, but then it would contact GitHub without being asked
- The lowest version of igor that an item needs, a licence and an author. Neither the manifests nor `index.json` have fields for them. A new one in `index.json` needs no new format, as unknown ones are ignored
- A library that a plugin requires has to be in the same repository, so a third-party plugin cannot build on the official `discord` without a copy of it. Taking it from the official source would be safe, but `igor -index` would then need the network
- Signed lists. A fingerprint does not help if the repository itself was taken over
- Private repositories, and going through a proxy
- Installing, updating and the list of what is installed on the screen. Today only a proposal of the model's is shown there

## Model profiles

Done: profiles in the config and `-profile`, `num_ctx` for Ollama, `write_plugins`, a profile for each chat with switching inside it, prompts that take the profile of their chat and keep it, changing a prompt's profile from the views or with `-set-profile`, the question before anything moves to another server, `approved_servers`, and pausing a schedule whose profile changed, with `"profile_changes"` in `tasks.auto_approve`. See [Model profiles](docs/model-profiles.md).

Still to do:

- Measure how well the model chooses a profile for a task: whether it does when a description fits, and leaves it alone otherwise. The profiles are described in the `profile` argument of `schedule_prompt` and `start_background_task`. If there are many, a `list_profiles` tool would keep those descriptions short
- Decided: an optional limit on runs per day for each profile, off by default, so that a scheduled prompt on a hosted model cannot run without bound. To decide when building: what happens at the limit. Suggested: further runs that day are skipped, the schedule is not paused, and the inbox says so
- A prompt lane for each server, so that tasks on different servers run at the same time
- `igor-server` reads the config only when it starts. A profile added or changed since then makes its schedules pause with a hint to restart it
- Each change of profile may make the model server load another model, 10 to 20 seconds in the tests on 2026-12-28, and can push out the one a chat is using. `tasks.chat_idle_seconds` can already hold tasks back while a chat is active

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

- ~~Random numbers in plugins: the model wrote `rnd` without parentheses~~ done: a function that takes no arguments can be called without them, since mechanical-basic v1.5.0
- ~~Whole-number division in plugins: both of qwen4's wrong answers on the first plugin-writing run came from it~~ done on 2026-12-30: the language notes now say when a variable is whole without looking it, and mechanical-basic v1.6.0 warns when a plugin is saved with a `/` between two values that are not visibly decimal. With both, 41 of 42 runs were correct and none failed on division
- ~~Warn when a profile's `reasoning_effort` is not one the model accepts. gemma4 ignores `low` without saying so~~ done, for Ollama 0.35.0 or later. See [Thinking levels](docs/model-profiles.md#thinking-levels)
- ~~An option in `igor-eval` to unload the server's models before a run, for comparing profiles fairly~~ done: `-unload`, which `make eval-profiles` uses. See [Comparing profiles](docs/evaluating.md#comparing-profiles)
- Eval tasks for schedules, the inbox and notes, which no task set covers
- Checks in the eval on what a run left in the workspace, not only on its answer: that a plugin was written, or what a file contains
- ~~Switching chats from inside a running session~~ done: the full-screen interface. See [The screen](docs/screen.md)
- ~~Line editing and history~~ done, on the screen. The line-by-line chat has neither
- ~~Streaming replies~~ done, on the screen: the answer as it is written, the current step and, with Ctrl-R, the model's thinking. The line-by-line chat streams only the thinking, with `-thinking`. Still open: naming the plugin while it is being written on servers that send a tool call only when it is complete, as Ollama does
- Hashing and signing functions for plugins. HMAC is needed to verify messages from Discord and Slack; plain hashes belong in mechanical-basic
- Viewing plugin logs on the screen. Today only `-plugin-log` shows them
- Let igor save notes on its own initiative, once there is a way to review them (today notes are only written when the user asks)
