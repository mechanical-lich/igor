# TODO

## igor-server

The first version is done: `igor-server` runs background prompts, and plugins or prompts at a set time, once or again and again; the chat can create, list, inspect and cancel them. See "Background tasks and schedules" in the README.

Deliberately left for later:

- More kinds of timing. A schedule has an interval or one time of day, optionally on some days of the week. Still open: cron expressions, days of the month, several times a day in one schedule, and time zones other than the server's
- Making sure a scheduled prompt looks at its earlier runs when it should. It has a tool for that, `previous_runs`, which the model has to think of calling. If it often does not, make the call for it at the start of each run, still as a tool result
- Triggered tasks: responding on Discord, acting as a Slack bot, and similar. They need secrets handling and permissions per trigger first
- A workspace per task, or locking within the shared one. At most one prompt task and one plugin task run at once, but they and an interactive chat can change the same files. Files are replaced in one step, so none is read half written; what is left is two of them changing the same file, where the last to write wins
- Delivering news outside the terminal, such as a desktop notification, an email or a channel. The inbox shows news on the screen or with `-inbox`, so nothing reaches a user who is not looking
- More coordination over the single model server. `tasks.chat_idle_seconds` can hold prompt tasks until chats go quiet, but a task that has already started is not paused when a chat begins. Measure how much the two slow each other down before going further
- Holding back a run while a chat is changing its plugin, as is done while a prompt task is. Today the schedule is paused, which is safe but has to be resumed by hand. It needs a marker from the chat, in the home folder, that goes stale if the chat is killed
- Saying which chat changed a plugin. igor knows which background prompt did, but of anything else only when the file was last changed
- Approving or restoring the plugin of a single run that failed because it had changed. Today it has to be set up again
- Perhaps one setting in place of `tasks.confirm_schedules` and `tasks.auto_approve`. Creating a schedule would be one more kind in the list, but the first is on by default and the second off, so old configs would need translating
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

Built, and off by default: `"plugin_mode": "index"` keeps workspace plugins out of the model's tool list and gives it one line about each instead. See "How the model sees plugins" in the README. `disabled_tools` drops built-in tools you never use.

- Next: measure it on a real model, with the commands under "Comparing the plugin modes" in the README, and make it the default if it holds up. The risk to look for is the model passing arguments less reliably to a plugin it knows only by its index line
- If the built-in set grows past roughly 15 to 20, tier it: a core set as real tools, and specialised ones (such as the conversion tools) listed in the index
- `disabled_tools` covers the built-in plugins only. The tools for schedules, background tasks and notes are written in Go and always there; a way to leave out the scheduling ones would save more than any single built-in
- Nothing limits how many plugins the index lists. At about 150 characters a line, 100 plugins take some 4,000 tokens

Ruled out for now: choosing the most relevant plugins per turn, or promoting recently used plugins to real tools. Both change the tool list between turns, which is the cache problem again.

## Model profiles

Wanted: several named models in one config, and one setting that picks which to use. The best settings belong to the model, not to igor. Measured on one server on 2026-12-28, `draft_num_predict` 1 made qwen4 faster than its default, but halved the speed of muse-glimmer-1.5. Changing the model name alone therefore gives a misleading comparison.

Proposed shape, not built:

```json
{
  "profile": "qwen4",
  "model": { "api": "ollama", "base_url": "http://localhost:11434/v1", "keep_alive": "2h" },
  "profiles": {
    "qwen4": { "model": { "name": "qwen4:latest", "reasoning_effort": "low", "draft_num_predict": 1 } },
    "muse": { "model": { "name": "muse-glimmer-1.5:latest", "reasoning_effort": "low" } }
  }
}
```

- `model` stays as the shared settings and a profile overrides only what it names, so configs without profiles keep working. `null` in a profile puts a setting back to the model's default
- That includes the server: `api`, `base_url`, `api_key_env` and `extra_body`. One profile can use Ollama at home and another OpenRouter. OpenRouter needs no `api` value of its own, as it is `"openai"` with a different address, key and `extra_body`
- A profile with its own `base_url` must not inherit `api_key_env`, or one server's key would be sent to another. It names its own or sends none
- Shared settings that only one `api` accepts, such as `keep_alive` and `draft_num_predict`, are an error today with the other. A profile that changes `api` should drop the inherited ones, and still give an error for one it sets itself
- Show the profile and server at the start of a chat. Moving to a hosted one sends the conversation, notes and tool results there, including those of a resumed chat
- A profile may also override the few settings outside `model` that depend on the model: `limits.max_tool_output`, `limits.max_steps` and `plugin_mode`. Not folders, network access or task limits, so that changing model never changes what plugins may do
- Decided: a profile really sets the context size. With `"api": "ollama"` igor sends `num_ctx` to match `context_tokens`, which today only tells igor when to trim. The OpenAI-compatible API has no such setting for each request, so work out what `context_tokens` should mean there; at the least it goes on deciding when to trim, and the README says that the size has to be set on the server
- A `-profile` flag on `igor`, `igor-server` and `igor-eval`. An unknown name is an error that lists the ones there are, and every profile is checked on load, not only the one in use
- `igor-eval` should save the profile and its full model settings with the results. Today they record the model name but not, for instance, `draft_num_predict`, so old results cannot be compared with certainty
- Decided: the profile can be switched inside a chat, in the full-screen interface and in the plain chat, and both show which one is in use. The model server then loads another model and reads the whole conversation again. If the new profile is on another server, above all a hosted one, the conversation, notes and tool results so far are sent there, so igor says that and asks before switching

### Choosing a profile for a task

Wanted: "write me a story every evening" runs on the model that writes well, even if that model is poor at writing plugins, while the chat stays on the usual one.

- An optional `description` on each profile, saying what it is good and bad at, for the model to choose by. For example: "Good at stories and long prose. Can call tools. Poor at writing plugins."
- An optional `profile` argument on `schedule_prompt` and `start_background_task`. Not on `schedule_plugin`, which uses no model
- List the profiles and descriptions in that argument's description, not in a separate tool. The model then sees them when it chooses, with no extra call to remember, and as they only change with the config the cached prompt stays valid. Leave the argument out when there is only one profile. If the list gets long, a `list_profiles` tool is the alternative
- Left out, a task uses `igor-server`'s own profile. The model should choose another only when the user asks or a description clearly fits
- Save the profile's name with the task or schedule, and show it in `list_tasks`, `task_status` and the question that asks the user to approve a schedule. For a hosted profile that question should name the server, since what the task reads is sent there
- If the profile has since been removed or renamed, fail with a clear error, and pause a schedule. Do not fall back to another model. A profile that was changed is covered below
- Decided: a profile setting `"write_plugins": false`, for models that write plugins badly, built as part of profiles and not later. It refuses writes to plugin files only: other files, such as a story, still have to be saved, so `write_file` cannot simply go in `disabled_tools`. The instructions on writing plugins are left out, which makes the prompt shorter
- Decided: if the profile a scheduled prompt was approved with is changed later, the schedule pauses and the user is asked to approve it again, seeing what changed, as for a changed plugin. `tasks.auto_approve` can accept this too, as a second kind beside `"plugin_changes"`, such as `"profile_changes"`: add it to `changes` in `internal/config`. A change accepted that way gets an inbox entry saying what changed. To decide when building: which changes count. Another server certainly does; another model on the same server, and changed model settings, need a rule
- Each change of profile may make the model server load another model, 10 to 20 seconds in the tests on 2026-12-28, and can push out the one a chat is using. Running waiting tasks with the same profile together would help, and `tasks.chat_idle_seconds` can already hold tasks back while a chat is active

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
