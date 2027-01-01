---
title: Schedules and timing
parent: Background work
nav_order: 1
description: Times, intervals, single runs and approval.
---

# Schedules and timing

A schedule runs a plugin or a prompt again and again, or once at a later time. For a plugin
that keeps watch without end, or reports events for igor to act on, see
[Threads](threads.md).

## Approving a schedule

A schedule keeps acting after the chat has ended, so
igor asks first, showing when it will run, the first run, and what it does. It
asks in the same way about a single run, giving its date and time.

- For a plugin, its script and its arguments. If the script is changed later, the
  schedule is paused until you approve it again; see [Resuming](schedule-changes.md#resuming). A single run fails
  instead, and you can ask igor to set it up again. If it has a summary, also the
  instruction and the model profile. If it uses [commands](commands.md), also what they
  run; the schedule is paused if one of them is changed.
- For both, where its results are sent, if anywhere: the
  [notification plugin](notifications.md), with the secrets and commands that it uses, and the
  [destination](notifications.md#destinations) with its details, if you named one. A later
  change to either does not pause the schedule or ask you again.
- For a prompt, the whole prompt, and a reminder that the model will use igor's
  tools with nobody watching. You are approving the request, not each thing the
  model does about it. If it is done in a [role](roles.md), also what the role is for, which
  tools and plugins it has, and its model.

Only `yes` or `y` approves it. With `-p` there is nobody to ask, so igor refuses
to create schedules unless `tasks.confirm_schedules` is `false`.

## Repeating schedules

A repeating schedule has one of two forms:

- **A time of day**, every day or on some days of the week. The first run is the
  next time it comes round. It follows the clock of the computer `igor-server`
  runs on, so 08:00 stays 08:00 when the clocks change. On the day they change
  there is still one run: a time that is skipped runs later by as much as the
  clocks moved (02:30 runs at 03:30), and a time that comes twice runs the first
  time. If the computer moves to another time zone, restart `igor-server`.
- **An interval**, such as `30m`, `12h`, `1h30m` or `1d`. The first run is one
  interval after the schedule is made, or straight away if you ask for that, and
  later runs keep to those times. `1d`
  means 24 hours, so it shifts by an hour when the clocks change.
  `tasks.min_interval_seconds`, and `tasks.min_prompt_interval_seconds` for a
  prompt or a plugin with a summary, apply only to this form.

If the server was off when runs were due, it does one run when it starts, not
all the missed ones.

## How long a run may take

A scheduled plugin is stopped after ten minutes, or after what
`tasks.plugin_timeout_seconds` says. That is a failed run, and the error says which limit
it was and how to change it.

A schedule can have a time limit of its own, longer or shorter. Say so when you ask for it:
"back up the photos every night at 2, it may take an hour". The question about the schedule
shows the limit. It goes for each run, for a single run too, and if there is a summary, for
the plugin that collects. Later you can change it yourself; igor cannot do so for a schedule
there is:

```bash
bin/igor -task <id> -set-time-limit 1h30m
```

A time is written like an interval, such as `90s`, `30m` or `2h`, and `default` goes back
to the config. No schedule may have more than two hours, unless you raise
`tasks.max_plugin_timeout_seconds`.

Plugin jobs run one at a time, so while a long one runs, all other scheduled plugins wait.

In a chat, a plugin has `limits.tool_timeout_seconds`, one minute by default. When igor
tries out a plugin for a long job before scheduling it, have it do so on a small part of
the work, or it is stopped.

## Single runs

A single run is a task that waits for its moment. You can give igor a delay
("in 10 minutes", "in 2 days") or a day and time ("tomorrow at 09:00", "Friday at
9am", "2026-12-25 09:00"); a time alone means the next time it comes round. If
the server is off at that moment, the task runs when it next starts. Until then
it is listed with your schedules and tasks, and you can cancel it. Afterwards it
is an ordinary finished task. While waiting it counts towards
`tasks.max_schedules`, not `tasks.max_queued`; the shortest intervals do not
apply to it.

## Writing a schedule by hand

igor and the server never talk to each other. They share the
JSON files in `tasks/`, so either can be started or stopped at any time, and
work queued with no server running waits for one. You can write a schedule by
hand, as `tasks/schedules/s-<date>-<time>-<4 hex digits>.json`:

```json
{
  "kind": "plugin",
  "title": "Sales report",
  "plugin": "sales_report",
  "args": {"region": "north"},
  "at": "08:00",
  "days": ["mon", "tue", "wed", "thu", "fri"]
}
```

Leave out `days` to run every day. For an interval, replace `at` and `days` with
`"every": "12h"`; a schedule cannot have both. With no `next_run`, a schedule
with `at` waits for that time, and one with `every` runs straight away. For a
prompt, use `"kind": "prompt"` with `"prompt": "..."` in place of `plugin` and
`args`. To have a plugin's output summarized, add `"summarize": "..."` with the
instruction. For a prompt, `"in_role": "storyteller"` names the [role](roles.md) to do it in. `"time_limit": "30m"` gives a plugin a time limit of its own. `"notify"` names the [destination](notifications.md#destinations) or
[notification plugin](notifications.md) to send results to, or is `"none"`; left out, the default in the config counts. Without a `fingerprint`, the server records the plugin as it is on the
first run, with the commands it uses, keeps a copy of it, and holds the schedule to that. The limits on number and interval apply only to schedules igor makes.
