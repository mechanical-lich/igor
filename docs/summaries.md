---
title: Collecting, then summarizing
parent: Background work
nav_order: 2
description: A plugin collects the data and the model words it.
---

# Collecting, then summarizing

For a report on data, a plugin collects and the
model only words it. Ask for it in a chat: "every morning at 8, tell me in three
lines what is new in logs/auth.log since yesterday". igor writes a plugin that
gathers the data, tests it, and schedules it with an instruction for the summary.
Each run then has two steps:

1. The plugin runs, like any scheduled plugin. If it fails, the run fails.
2. The model is asked once. It is given the instruction, what the plugin returned
   and the previous summary, and nothing else: not your notes, not the chat. It has
   no tools. What it answers is the result of the run and appears in the inbox.

The plugin decides whether there is anything to report. If not, the model is not
asked, and the run is recorded as having nothing to report. The plugin says so by
returning a map with `"notify": false`, or by returning nothing, blank text or an
empty list or map without printing anything. For example:

```basic
function manifest()
    return {"name": "failed_logins", "description": "Collect today's failed logins."}
endfunction

function run(args)
    let found = []
    for each entry in split(file_read("logs/auth.log"), "\n")
        if startswith(entry, today()) and contains(entry, "Failed password") then
            found = push(found, entry)
        endif
    next
    return {"notify": len(found) > 5, "data": found}
endfunction
```

The model is given what the plugin reports, and not the map around it:

| The plugin returns | What is passed on |
|---|---|
| `"3 new logins"`, or anything else that is not such a map | All of it |
| `{"notify": true, "text": "3 new logins"}` | `3 new logins` |
| `{"notify": true, "count": 3, "since": "08:00"}` | The map without `notify`, as JSON |
| A map with `"data"`, whatever else is in it | What is in `data`, unless that is empty |

`"message"` means the same as `"text"`. With another name, or with more beside it, the
names are passed on too, as a number alone would say little. Whatever the plugin printed goes in front. `notify`
must be `true` or `false`; anything else fails the run. Text that merely looks like such a map does not
count, so a line in a log cannot silence the report.

If the results are [sent somewhere](notifications.md), a run with nothing to report sends
nothing.

All of this works for a scheduled plugin without a summary too. What is passed on is then
the result of the run, which the inbox shows and a notification sends. The one difference
is that a map without `notify`, or with one that is not `true` or `false`, is a result like
any other there, and is kept as it is.

The record of a run keeps the first 50,000 characters of what was collected, also if
the summary fails, and `bin/igor -task <id>` shows it below the summary. If that is too
much for `model.context_tokens`, the model gets the beginning, with a mark where it was
cut, so a plugin should put what matters most first. The previous summary is cut in the
same way if it is long.

The first step runs with the plugin tasks and the second waits its turn with the
prompts, so a summary can be late when a long prompt is running, but holds up no other
plugin. If `igor-server` stops in between, or while the model is writing, the summary
is made when it runs again, from what was already collected. The shortest interval is
the one for prompts. A summary has a model profile, as a prompt does; see [Model profiles](model-profiles.md). It can also be added to a single run. To change the instruction, cancel the
schedule and make a new one.

## From a command

A plugin can collect from outside the workspace too, by running a
[command](commands.md) that you have defined. This one reports on the web server only if
its log has errors, using the command `web1_log` from that page:

```basic
function manifest()
    return {"name": "web1_errors", "description": "Collect today's nginx errors on web1."}
endfunction

function run(args)
    let found = []
    for each entry in split(command("web1_log", {"unit": "nginx", "day": today()}), "\n")
        if contains(entry, "[error]") then
            found = push(found, entry)
        endif
    next
    return {"notify": len(found) > 0, "data": found}
endfunction
```

If the server cannot be reached, the command fails and so does the run, which the inbox
tells you. No cron job has to copy files into the workspace.

## Why the model gets no tools

Collected data can hold text that somebody else wrote, such as a made-up
user name in a failed login that reads like an order to igor. Without tools there is
nothing such text can set off. There are limits:

- Planted text can still make a summary wrong. That is why the plugin, and not the
  model, decides whether to report.
- The model cannot look further into something odd. A job that needs that has to be a
  scheduled prompt.
- This is about scheduled runs. When igor tests the plugin in a chat, the model there
  reads what it returns, and that one has tools. Asked later how the schedule is doing,
  it is shown the summaries but not the collected data.
