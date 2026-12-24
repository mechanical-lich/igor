# TODO

## igor-server

A long-running process that runs igor tasks without someone at the prompt.

- Cron jobs / scheduled tasks
- Scheduled scripts, with no model involved in the repeat runs. When the user asks for something recurring ("generate this report every 12 hours"), igor writes a plugin that produces the report, runs it once to check the result, and schedules that plugin with fixed arguments. Every later run executes the script directly in the sandbox; the model is only needed again if the user asks to change it.
  - A schedule entry is a plugin name, its arguments, an interval or cron expression, and where the output goes
  - Runs use the same sandbox and limits as any tool call
  - Each run is recorded (time, result or error) so the interactive igor can report how a schedule is doing
  - Record the plugin file's hash when scheduling, so a later edit to the plugin is noticed rather than silently changing what the job does
  - Decide what happens on failure: retry, pause after repeated failures, and whether to hand the error to the model to fix or only tell the user
- Long-running background tasks
- Triggered tasks: responding on Discord, acting as a Slack bot, and similar

## Interactive igor and the server

- The igor a user talks to can schedule cron jobs and queue background tasks, through tools such as schedule a plugin, list schedules, and cancel one
- It can query those tasks to see how they are going

## Foundations these depend on

- ~~Conversation memory limits~~ done: old tool output is cut, then old turns are folded into a summary note. Possible follow-up: have the model write the summary of removed turns.
- Persistence: save and resume conversations; a notes file igor keeps across sessions
- Secrets: let a plugin use an API key or bot token without it being readable from the workspace

## Open design questions

- Decided: there are two kinds of task, a full agent run (a prompt, the model decides what to do) and a direct plugin call (no model). Recurring work should be a direct plugin call wherever a script can do it. Still open: whether a third kind is wanted, a script that runs unattended and calls the model only for one step, such as wording a summary of the data it gathered.
- Workspaces: one shared workspace needs locking so two tasks cannot overwrite each other; one per task needs a way to share results.
- Where results go: a file, a reply on the channel that triggered the task, or an inbox the interactive igor shows.
- Permissions per trigger: messages from Discord or Slack are untrusted input. Decide which tools a triggered task may use, and whether it may write plugins or schedule further tasks.
- Limits on what the model may schedule: number of tasks, minimum interval, and whether scheduling needs the user's confirmation.
- One model server: a queue, with interactive use taking priority over background work.

## Smaller items

- Streaming replies, line editing and history, in-chat commands
- Reload plugins when a file they import from `plugins/lib` changes
