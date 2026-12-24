# TODO

## igor-server

A long-running process that runs igor tasks without someone at the prompt.

- Cron jobs / scheduled tasks
- Long-running background tasks
- Triggered tasks: responding on Discord, acting as a Slack bot, and similar

## Interactive igor and the server

- The igor a user talks to can schedule cron jobs and queue background tasks
- It can query those tasks to see how they are going

## Foundations these depend on

- ~~Conversation memory limits~~ done: old tool output is cut, then old turns are folded into a summary note. Possible follow-up: have the model write the summary of removed turns.
- Persistence: save and resume conversations; a notes file igor keeps across sessions
- Secrets: let a plugin use an API key or bot token without it being readable from the workspace

## Open design questions

- Two kinds of task: a full agent run (prompt, model decides) and a direct plugin call (no model, cheap and repeatable). Cron jobs often only need the second.
- Workspaces: one shared workspace needs locking so two tasks cannot overwrite each other; one per task needs a way to share results.
- Where results go: a file, a reply on the channel that triggered the task, or an inbox the interactive igor shows.
- Permissions per trigger: messages from Discord or Slack are untrusted input. Decide which tools a triggered task may use, and whether it may write plugins or schedule further tasks.
- Limits on what the model may schedule: number of tasks, minimum interval, and whether scheduling needs the user's confirmation.
- One model server: a queue, with interactive use taking priority over background work.

## Smaller items

- Streaming replies, line editing and history, in-chat commands
- Reload plugins when a file they import from `plugins/lib` changes
- Remove the `replace` line in `go.mod` once the needed mechanical-basic release is tagged
- Single-line `IF cond THEN statement` (needs a syntax mode in mechanical-basic)
