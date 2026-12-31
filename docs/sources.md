---
title: Sources of events
parent: Background work
nav_order: 6
description: Plugins that run without end or on a timer, and what igor does when they report something.
---

# Sources of events

A [schedule](schedules.md) does its work and is done. A source keeps watch: a plugin that
tells igor each time that something has happened, for as long as `igor-server` runs. igor
then sends you a message, or runs another plugin. The model has no part in it.

There are two halves, and you decide about both in `igor.json`:

- **The plugin** reports events, by calling `emit()`. It may run without end, or on a timer.
- **The rule** says what comes of an event. igor carries it out, not the plugin.

They are apart for a reason. igor can write and change plugins, so nothing that a plugin
says or does can change what its events may do.

(This has nothing to do with the [places that plugins are installed from](installing.md),
which are also called sources, and are under `plugin_sources` in the config.)

## Setting one up

This has a line sent to you whenever a new line with the word `ERROR` is added to a file in
the workspace.

1. Set up a way to send [notifications](notifications.md), if you have none. Here it is a
   [destination](notifications.md#destinations) called `ops`.
2. Save the [plugin below](#a-plugin-that-watches-a-file) as
   `workspace/plugins/watch_lines.bas` in the home folder.
3. Add the source to `igor.json`:

   ```json
   {
     "sources": {
       "errors": {
         "plugin": "watch_lines",
         "run": "continuous",
         "args": {"path": "app.log", "word": "ERROR"},
         "events": {"do": "notify", "to": "ops"}
       }
     }
   }
   ```

4. Look at the plugin and approve it:

   ```bash
   bin/igor -start-source errors
   ```

5. Start `igor-server`, or restart it, as it reads the config when it starts.

## Settings

| Setting | Meaning |
|---|---|
| The name | Small letters, digits, `-` and `_`, 40 at most |
| `plugin` | The plugin that reports the events. It needs no mark in its manifest |
| `run` | `"continuous"`, or when to run it: a gap such as `"5m"`, a time of day such as `"08:00"`, or `{"at": "08:00", "days": ["mon", "thu"]}` |
| `args` | Optional. The arguments for the plugin |
| `events` | The [rule](#the-rule) |
| `max_per_hour` | How many events are accepted in an hour: 60 by default, 3,600 at most |
| `max_restarts` | For a continuous one: how many times in a row it is [started again](#when-it-ends-by-itself). 10 by default, 1,000 at most, and `0` for never |
| `description` | Optional. A few words for the lists, 200 characters at most |

Only the config makes a source, and the config file cannot be inside the workspace then.
igor can write the plugin for you, but cannot make it run. Restart `igor-server` after a
change. If you take a source out, its approval and the ids of its events are deleted when
the server next starts.

## The rule

| `do` | What igor does | Needs |
|---|---|---|
| `"notify"` | Sends the text of the event | `to`, the name of a [destination](notifications.md#destinations) or a notification plugin |
| `"run"` | Runs another plugin with the event | `plugin`, and `args` if it takes others as well |

Events are dealt with one after the other, in the order in which they came.

### Sending

The message has the name of the source as its `title` and `job`, and `event` as its
`status`. It is sent at once, also while a long job is running. Like any other notification
it is sent once: if that [fails](notifications.md#if-sending-fails), it is not tried again,
and the inbox says so.

### Running a plugin

The plugin gets the event as an argument called `event`, beside those in `args`:

```json
{
  "event": {
    "text": "ERROR disk full",
    "id": "app.log 1798761600 2210",
    "data": null,
    "source": "errors",
    "time": "2026-12-31T19:20:00-05:00"
  }
}
```

`id` is empty and `data` is `null` if the source gave none. So a plugin might begin with
`let event = args["event"]`, and use `event["text"]`. If it lists `event` in its manifest,
the type is `object`.

It is a task like any other: it waits its turn with the scheduled plugins, has their
[time limit](schedules.md#how-long-a-run-may-take), and is in the Tasks view and the inbox.
What it returns is sent where the results of your tasks go. To change that for this plugin,
use `-set-notify` with the id that `bin/igor -task errors` gives for it. If it fails
`tasks.max_failures` times in a row, the source stops and waits for you.

An event can hold text from others, such as a line of a log that strangers can write to.
The plugin has to treat it as such.

## Writing the plugin

### `emit(event)`

```basic
emit("The backup has finished")
emit({"text": "Order 1004 failed", "id": "order-1004", "data": {"order": 1004}})
```

| Part | What it is |
|---|---|
| `text` | What happened. Secrets are blanked in it, characters that could upset a terminal are made visible, and it is cut off after 8,000 characters |
| `id` | Optional, text or a whole number, 200 characters at most. igor skips an event whose id this source has used before |
| `data` | Optional. Anything else for a plugin that the rule runs, up to 32 KB as JSON |

It returns a map that says whether igor accepted the event:

| `accepted` | `reason` | |
|---|---|---|
| `true` | empty | It is written down, and is dealt with even if `igor-server` is killed the next moment |
| `false` | `duplicate` | There was one with this id |
| `false` | `limit` | There were too many in the last hour, or 100 are waiting. Its id does not count as used, so it can be tried again later |
| `false` | `not a source` | This plugin is not running as a source |

A plugin that starts again often does not know how far it had come. Give events an id, and
it can report too much and not too little. igor remembers the last 5,000 ids of each source,
also when it is restarted.

`emit` raises an error if it is not given an event, or if the event could not be written
down.

You or igor can try out such a plugin in a chat. Nothing comes of its events there. The
result says what they would have been.

### `wait(seconds)`

Only a continuous plugin has this. It takes up to 3,600 seconds, and fractions such as
`0.5`. A continuous plugin is a loop with a `wait` in it:

```basic
function run(args)
    while true
        ' ... look whether something has happened, and emit() it ...
        wait(5)
    wend
endfunction
```

When the source is stopped, the plugin ends there and then, wherever it is. So write down how
far it has come as it goes along, and not at the end.

- It has no limit on its time or its loops. If it has not called `wait` for ten minutes, the
  lists say so, as it may be in a loop that does nothing but keep the computer busy.
- What it prints goes to its log, as with `log_write`. To read it:
  `bin/igor -plugin-log watch_lines`. The log is kept to 512 KB.
- Its variables stay for as long as it runs. A list that only ever grows will fill the memory.
- `notify()` does nothing in the plugin of a source. What it has to say goes by the rule.
- It runs beside the scheduled plugins, not in turn with them. If another plugin uses the
  same files, the last to write wins.

### On a timer

With `"run": "5m"` the plugin is run every five minutes, looks once, emits what is new, and
ends. It cannot `wait`. It is a schedule in every way but where it comes from: it takes its
turn with the others, may take ten minutes, and is paused after three failures in a row.
What it returns is not sent anywhere, as events are what it is for. A failure is.

Choose this if it is enough to look now and then. A continuous plugin is for what has to be
quick, or stay connected.

## Approval

You define the source, but a plugin's code can be changed by igor. So the version that runs
is always one you have seen:

- **A new source does not run.** It is in your inbox until you have looked at its plugin and
  said yes, with `bin/igor -start-source <name>`, or with `r` in the Tasks view or the Inbox.
- **If the code changes, it stops,** within a second or so, and waits for you in the same way.
  You are shown what is different, and can approve it or put the old version back. If a
  background prompt is changing the plugin, the approved version goes on until that is done.
- **The plugin that a `run` rule names** is treated the same. The source does not run
  while that one waits for you.
- If a plugin uses a [secret](secrets.md) or a [command](commands.md), the question says so,
  and the rules for those apply.

You are asked even with `tasks.confirm_schedules` turned off, and `plugin_changes` in
`tasks.auto_approve` does not count for sources. igor itself can neither start nor approve
one.

As with schedules, the notification plugin that a `notify` rule sends through is not asked
about when its code changes, unless it uses a secret.

## Watching over it

The Tasks view and `bin/igor -tasks` show each source: whether it runs and since when, or why
not, its last event, how many were accepted and dropped in the last hour, and how often it
was started again. `bin/igor -task <name>` has all of it.

| Command | What it does |
|---|---|
| `bin/igor -stop-source <name>` | Stops it, within a second or so. A run of one on a timer that has begun is allowed to finish. It stays stopped when the server restarts, and events that are waiting stay where they are |
| `bin/igor -start-source <name>` | Starts it again, after asking you if there is something to approve |

### When it ends by itself

If a continuous plugin fails, or simply comes to its end, it is started again after 5
seconds, then 10, then 20 and so on, up to 15 minutes. If it has run well for ten minutes,
that starts afresh. After `max_restarts` times in a row it stays stopped. That is in your
inbox, and is sent to your default in `tasks.notify`, if you have one.

### Too many events

Events over `max_per_hour` are dropped. You are told once, with a message where the events go
(for a `run` rule, to your default) and in the inbox, and not again until an hour has passed
in which none were dropped.

### Stopping and starting igor-server

- When you stop `igor-server`, continuous plugins are stopped at once, also in `wait`.
  When it starts, so do they.
- If it is killed, no event that was accepted is lost, and none is dealt with twice. If one
  was on its way, nobody can tell whether it arrived: it counts as failed, and is not sent again.
- Only one `igor-server` can run for a home folder, so a source never runs twice.

## A plugin that watches a file

It emits each new line of a file in the workspace that contains a certain word.

`workspace/plugins/watch_lines.bas`:

```basic
function manifest()
    return {
        "name": "watch_lines",
        "description": "Report each new line of a file that contains a word. Runs without end, as a source.",
        "params": [
            {"name": "path", "description": "The file", "required": true},
            {"name": "word", "description": "What a line has to contain", "required": true},
            {"name": "seconds", "type": "number", "description": "How often to look, 1 by default"}
        ]
    }
endfunction

function run(args)
    let path = args["path"]
    let word = args["word"]
    ' How far the file was read is kept in the workspace, for when this starts again.
    let notes = "watch_lines/" + replace(path + " " + word, "/", "_") + ".json"
    let place = {}
    if file_exists(notes) then
        place = json_parse(file_read(notes))
    else
        ' The very first time, what is in the file already is not new.
        place = beginning(0)
        if file_exists(path) then place = after(place, whole_lines(file_read(path)))
        file_write(notes, json_stringify(place))
    endif
    log_write("Watching " + path + " for " + word)
    while true
        if file_exists(path) then place = look(path, word, notes, place)
        wait(get(args, "seconds", 1))
    wend
endfunction

' Reports what is new, and returns how far the file has been read.
function look(path, word, notes, place)
    let text = whole_lines(file_read(path))
    if not continues(text, place) then
        log_write(path + " was cut short or replaced, so it is read from the start")
        place = beginning(place["since"])
        file_write(notes, json_stringify(place))
    endif
    if len(text) = place["size"] then return place
    let at = place["size"]
    for each line in split(mid(text, at + 1), "\n")
        at = at + len(line) + 1
        if contains(line, word) then
            ' If igor-server is killed before the notes are written, the same lines come
            ' again, with the same ids, and igor skips them.
            let took = emit({"text": line, "id": path + " " + str(place["since"]) + " " + str(at)})
            if not took["accepted"] then log_write("Not accepted (" + took["reason"] + "): " + line)
        endif
    next
    place = after(place, text)
    file_write(notes, json_stringify(place))
    return place
endfunction

' The text up to the last line break. A line that is still being written waits.
function whole_lines(text)
    let lines = split(text, "\n")
    return left(text, len(text) - len(lines[len(lines) - 1]))
endfunction

' Nothing of the file has been read. The time tells lines of this file from those that
' were in the same place in the one before it, so it has to be later than that one's.
function beginning(before)
    return {"since": max(timestamp(), before + 1), "size": 0, "tail": ""}
endfunction

' All of this text has been read. Its end is kept, to know the file by.
function after(place, text)
    return {"since": place["since"], "size": len(text), "tail": right(text, 200)}
endfunction

' Whether the file still begins with what was read of it.
function continues(text, place)
    let size = len(place["tail"])
    if len(text) < place["size"] then return false
    return size = 0 or mid(text, place["size"] - size + 1, size) = place["tail"]
endfunction
```

- **The file need not be there** at first, or may go away for a while. The plugin waits for it.
- **If it is cut short or replaced,** as happens when a log is rotated, it is read from the start.
- **After a restart** it goes on where it was, so lines that were added meanwhile are reported
  and none is reported twice. For that it keeps notes in `watch_lines/`, and gives each event
  an id: the file, when that was begun, and the place of the line in it. The notes are written
  after the events, so if everything is cut off in between, the ids keep them from coming twice.
- The file can be no larger than `limits.max_file_bytes`, 1 MB by default. Over that the
  plugin fails, and in the end stays stopped.
- To watch two files, or for two words, make two sources with the same plugin.

## What is not there yet

- Asking the model about an event. `"do": "ask"` is planned, and refused until then.
- Websockets, so that a plugin can stay connected to a service and be told of things. Until
  then it can only ask again and again.
- Trying again to send an event.
- Picking up changes to the config without a restart.
