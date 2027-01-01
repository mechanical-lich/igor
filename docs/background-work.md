---
title: Background work
nav_order: 4
description: Tasks and schedules that igor-server runs by itself.
---

# Background work

`igor-server` is a second program that does work while nobody is at the
prompt. Leave it running in a terminal, with the same config file as `igor`:

```bash
bin/igor-server
```

It prints a line for each thing it does. Ctrl-C stops it: a plugin that is
running finishes first, and a prompt task is interrupted and marked as failed. A plugin
can take up to ten minutes, or [longer](schedules.md#how-long-a-run-may-take) if you allowed
that; the server prints which one it waits for, and for how long at most. A second Ctrl-C quits at once: the plugin ends where it is, and is
marked as failed when the server next starts. Only one server can run per home folder.

There are two kinds of task, and a plugin can have a summary added:

| Kind | What happens | Use it for |
|---|---|---|
| Plugin | Runs one plugin with fixed arguments. The model is not involved. | Anything a script can do, above all recurring work |
| Plugin with a summary | Runs one plugin, then asks the model once, without any tools, to put what it returned into words | Recurring reports, such as what is new in a log |
| Prompt | Gives a prompt to the model in a new conversation with your notes and igor's usual tools | One-off jobs that need judgement, and recurring ones that need it, or fresh writing, every time |

Besides these, `igor-server` runs the [threads](threads.md) in your config: plugins that
keep watch without end, and report events that igor then acts on.

## Asking for a task

Ask igor in a chat, for example "generate the sales report
every weekday at 8am" or "check the site every 12 hours". igor writes a plugin,
runs it once to check it, and schedules it. From then on the server runs the
plugin directly. For a one-off job, ask igor to do it in the background.

If every run needs the model, igor schedules a prompt instead: for example
"write a new haiku every morning" or "look through the project every Friday and
tell me what needs attention". Each run is a new conversation, but it can look up its own
last 20 answers, so "a haiku you have not written before" or "what has changed
since yesterday" works. igor should use a plugin wherever a script can do the job,
because it is quicker, does the same thing every time and leaves the model
server free.

Either kind can also run just once, later: "remind me in 10 minutes", "fetch the
results tomorrow at 9". And a repeating one can start right away: "write a haiku
every 15 minutes, starting now".

A prompt task sees nothing of the chat that started it, and cannot schedule or
queue further work.

A prompt is done in the [role](roles.md) of the chat that started it, or in another that you
name: "have the storyteller write the next chapter in the background". igor shows you what that
role can use and asks first. Each run goes by the role as it is in the config, which `igor-server` reads
when it starts. If the role is no longer there, the run fails.

## What runs at the same time

At most one plugin task and one prompt task, where a
summary being written counts as a prompt. [Threads](threads.md) run beside
both, each by itself. The
two kinds do not wait for each other, so your 8am report is on time even if a
prompt has been running for an hour. Within a kind, tasks run one at a time, oldest
first, except that prompts waiting for the same model profile run together, so that
the model server changes model less often. Two prompts at once would slow each other down on one model, and two scripts could
collide on the same files. A schedule whose previous run has not finished when the
next is due skips that one.

## Checking and cancelling

Use the Tasks and Schedules views, ask igor, or use
`-tasks`, `-task <id>` and `-cancel <id>`. Removing a schedule also cancels a run of it that is waiting,
but not one that has started. Each prompt task also writes a session log, whose
path is shown by `-task`.

## Limits

- One time of day for each schedule, in the server's time zone. For several
  times a day, make several schedules. Cron expressions are not supported, nor
  are days of the month.
- Tasks work in the same workspace as each other and as your chats. A plugin, a
  prompt task and a chat can change the same files at the same time. No file is
  ever read half written, but if two of them read, change and replace the same
  one, the last to write wins.
- Results stay in the task's record, and in whatever files the task writes.
  You are told what finished in the inbox. To be told at the time, set up a
  [notification plugin](notifications.md). A
  record keeps the first 50,000 characters of a result.
- A prompt task, scheduled or not, and a chat share the model server. On a local model
  they slow each other down, because the server re-reads each conversation when
  it switches between them. Set `tasks.chat_idle_seconds` to make prompt tasks
  wait until you have stopped chatting. Scheduled plugins still run on time. A
  prompt task that has already started is not paused when you begin to chat, and
  one that is waiting does not start for as long as you keep chatting.
- `igor-server` needs macOS, Linux or a BSD. It does not start itself after a
  reboot.
