---
title: Threads
parent: Background work
nav_order: 6
description: Plugins that igor-server keeps running, also connected to a service, and what igor does when they report something.
---

# Threads

A thread is a plugin that `igor-server` keeps running. A [schedule](schedules.md) does its
work and is done. A thread keeps watch, and tells igor each time that something has happened.
igor then sends you a message, or runs another plugin, and the model has no part in that. Or, for
messages that people write, it has the model [answer](answering-messages.md).

The word is used for other things too. A thread here is neither one of the operating system
nor a thread of messages in a chat service such as Discord or Slack.

There are two halves, and you decide about both in `igor.json`:

- **The plugin** reports events, by calling `emit()`. It runs without end.
- **The rule** says what comes of an event. igor carries it out, not the plugin.

They are apart for a reason. igor can write and change plugins, so nothing that a plugin
says or does can change what its events may do.

## Setting one up

This has a line sent to you whenever a new line with the word `ERROR` is added to a file in
the workspace.

1. Set up a way to send [notifications](notifications.md), if you have none. Here it is a
   [destination](notifications.md#destinations) called `ops`.
2. Save the [plugin below](#a-plugin-that-watches-a-file) as
   `workspace/plugins/watch_lines.bas` in the home folder.
3. Add the thread to `igor.json`:

   ```json
   {
     "threads": {
       "errors": {
         "plugin": "watch_lines",
         "args": {"path": "app.log", "word": "ERROR"},
         "events": {"do": "notify", "to": "ops"}
       }
     }
   }
   ```

4. Look at the plugin and approve it:

   ```bash
   bin/igor -start-thread errors
   ```

5. Start `igor-server`, or restart it, as it reads the config when it starts.

## Settings

| Setting | Meaning |
|---|---|
| The name | Small letters, digits, `-` and `_`, 40 at most |
| `plugin` | The plugin that reports the events. It needs no mark in its manifest |
| `args` | Optional. The arguments for the plugin |
| `events` | The [rule](#the-rule), or a [list of them](#several-rules) |
| `max_per_hour` | How many events are accepted in an hour: 60 by default, 3,600 at most |
| `max_waiting` | How many [messages](answering-messages.md#the-rule) can wait for the model. 5 by default |
| `max_restarts` | How many times in a row it is [started again](#when-it-ends-by-itself). 10 by default, 1,000 at most, and `0` for never |
| `description` | Optional. A few words for the lists, 200 characters at most |

Only the config makes a thread, and the config file cannot be inside the workspace then.
igor can write the plugin for you, but cannot make it run. Restart `igor-server` after a
change. If you take a thread out, its approval and the ids of its events are deleted when
the server next starts.

## The rule

| `do` | What igor does | Needs |
|---|---|---|
| `"notify"` | Sends the text of the event | `to`, the name of a [destination](notifications.md#destinations) or a notification plugin |
| `"run"` | Runs another plugin with the event | `plugin`, and `args` if it takes others as well |
| `"ask"` | Has the model answer it, as a message that somebody wrote | `role`, `reply`, `allow` and more; see [Answering messages](answering-messages.md) |

Events are dealt with one after the other, in the order in which they came. For messages it is
[a little different](answering-messages.md#who-waits-for-whom).

### Several rules

`events` can also be a list, for a thread whose events are not all to be treated alike. Each rule then says
with `allow` which events it is for:

```json
{
  "events": [
    {"do": "run", "plugin": "status", "allow": {"senders": ["u-ada"], "places": ["c-ops"]}},
    {"do": "notify", "to": "ops"}
  ]
}
```

- They are tried in order, and the **first** that matches decides. An event that none matches is refused:
  `emit` returns `refused`, and nothing comes of it.
- `allow` has two lists, `senders` and `places`, and the event needs to have both its `sender` and its `place`
  in them, as its [plugin](answering-messages.md#what-an-event-needs) gives them. An empty or missing list
  matches nothing, and `["*"]` matches all. An event that does not say both matches no `allow`.
- **Without `allow` a rule is for every event.** So only the last one can do without. A rule with
  `"do": "ask"` always needs it, also as the only one: who may ask has to be written down.
- A single rule can have `allow` too.
- `max_per_hour` counts for all rules together.

There can be 20 rules. If one of them has a mistake, the error names its place in the list. igor also warns you
of a rule that is never used because those before it allow all that it does.

### Sending

The message has the name of the thread as its `title` and `job`, and `event` as its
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
    "thread": "errors",
    "time": "2026-12-31T19:20:00-05:00"
  }
}
```

If the thread said who sent it, as for a [message](answering-messages.md#what-an-event-needs), the event also has
`sender`, `sender_name`, `place`, `place_name`, `conversation` and `reply`.

`id` is empty and `data` is `null` if the thread gave none. So a plugin might begin with
`let event = args["event"]`, and use `event["text"]`. If it lists `event` in its manifest,
the type is `object`.

It is a task like any other: it waits its turn with the scheduled plugins, has their
[time limit](schedules.md#how-long-a-run-may-take), and is in the Tasks view and the inbox.
What it returns is sent where the results of your tasks go. To change that for this plugin,
use `-set-notify` with the id that `bin/igor -task errors` gives for it. If it fails
`tasks.max_failures` times in a row, the thread stops and waits for you.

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
| `id` | Optional, text or a whole number, 200 characters at most. igor skips an event whose id this thread has used before |
| `data` | Optional. Anything else for a plugin that the rule runs, up to 32 KB as JSON |

With the rule `"ask"`, a [message needs more](answering-messages.md#what-an-event-needs): who wrote it,
where, and what it takes to answer. Other rules can do with less: `sender` and `place`, if they have
an `allow`.

It returns a map that says whether igor accepted the event:

| `accepted` | `reason` | |
|---|---|---|
| `true` | empty | It is written down, and is dealt with even if `igor-server` is killed the next moment |
| `false` | `duplicate` | There was one with this id |
| `false` | `limit` | There were too many in the last hour, or 100 are waiting. Its id does not count as used, so it can be tried again later |
| `false` | `not a thread` | This plugin is not running as a thread |
| `false` | `refused` | [No rule](#several-rules) is for it |
| `false` | `incomplete`, `busy` | Only for [messages](answering-messages.md#what-an-event-needs) |

A plugin that starts again often does not know how far it had come. Give events an id, and
it can report too much and not too little. igor remembers the last 5,000 ids of each thread,
also when it is restarted.

`emit` raises an error if it is not given an event, or if the event could not be written
down.

You or igor can try out such a plugin in a chat. Nothing comes of its events there. The
result says what they would have been.

### `wait(seconds)`

Only the plugin of a thread has this. It takes up to 3,600 seconds, and fractions such as
`0.5`. Such a plugin is a loop with a `wait` in it:

```basic
function run(args)
    while true
        ' ... look whether something has happened, and emit() it ...
        wait(5)
    wend
endfunction
```

How long it waits is how often it looks: `wait(30)` for every half a minute, `wait(300)` for
every five minutes. For something that is to run at a set time, and then be done, use a
[schedule](schedules.md).

When the thread is stopped, the plugin ends there and then, wherever it is. So write down how
far it has come as it goes along, and not at the end.

- It has no limit on its time or its loops. If it has not called `wait` or `ws_read` for ten
  minutes, the lists say so, as it may be in a loop that does nothing but keep the computer busy.
- What it prints goes to its log, as with `log_write`. To read it:
  `bin/igor -plugin-log watch_lines`. The log is kept to 512 KB.
- Its variables stay for as long as it runs. A list that only ever grows will fill the memory.
- `notify()` does nothing in the plugin of a thread. What it has to say goes by the rule.
- It runs beside the scheduled plugins, not in turn with them. If another plugin uses the
  same files, the last to write wins.

### `stop_thread(reason)`

Ends the plugin and the thread, and igor does not start it again. It is for when that would be of
no use, such as for a token that the service refuses. The reason is shown to you in the lists and the
inbox, and is sent to your default in `tasks.notify`, if you have one. Once it is dealt with, start the
thread with `bin/igor -start-thread <name>`. Only the plugin of a thread can use this function, and it
does not return, not even in `try`.

## Approval

You define the thread, but a plugin's code can be changed by igor. So the version that runs
is always one you have seen:

- **A new thread does not run.** It is in your inbox until you have looked at its plugin and
  said yes, with `bin/igor -start-thread <name>`, or with `r` in the Tasks view or the Inbox.
- **If the code changes, it stops,** within a second or so, and waits for you in the same way.
  You are shown what is different, and can approve it or put the old version back. If a
  background prompt is changing the plugin, the approved version goes on until that is done.
- **The plugin that a `run` rule names** is treated the same. The thread does not run
  while that one waits for you.
- If a plugin uses a [secret](secrets.md) or a [command](commands.md), the question says so,
  and the rules for those apply.

You are asked even with `tasks.confirm_schedules` turned off, and `plugin_changes` in
`tasks.auto_approve` does not count for threads. igor itself can neither start nor approve
one.

As with schedules, the notification plugin that a `notify` rule sends through is not asked
about when its code changes, unless it uses a secret.

## Watching over it

The Tasks view and `bin/igor -tasks` show each thread: whether it runs and since when, or why
not, its last event, how many were accepted and dropped in the last hour, and how often it
was started again. If its plugin uses [websockets](#staying-connected-to-a-service), they also show
the host it is connected to, since when, and when the last message came, or since when it is not
connected. `bin/igor -task <name>` has all of it.

| Command | What it does |
|---|---|
| `bin/igor -stop-thread <name>` | Stops it, within a second or so. It stays stopped when the server restarts, and events that are waiting stay where they are |
| `bin/igor -start-thread <name>` | Starts it again, after asking you if there is something to approve |

### When it ends by itself

Unless it called [`stop_thread`](#stop_threadreason), a plugin that fails or simply comes to its end is started again after 5
seconds, then 10, then 20 and so on, up to 15 minutes. If it has run well for ten minutes,
that starts afresh. After `max_restarts` times in a row it stays stopped. That is in your
inbox, and is sent to your default in `tasks.notify`, if you have one.

### Too many events

Events over `max_per_hour` are dropped. You are told once, with a message where the events go
(for a `run` rule or a list of rules, to your default) and in the inbox, and not again until an hour has passed
in which none were dropped.

### Stopping and starting igor-server

- When you stop `igor-server`, threads are stopped at once, also in `wait`. When it
  starts, so do they.
- If it is killed, no event that was accepted is lost, and none is dealt with twice. If one
  was on its way, nobody can tell whether it arrived: it counts as failed, and is not sent again.
- Only one `igor-server` can run for a home folder, so a thread never runs twice.

## A plugin that watches a file

It emits each new line of a file in the workspace that contains a certain word.

`workspace/plugins/watch_lines.bas`:

```basic
function manifest()
    return {
        "name": "watch_lines",
        "description": "Report each new line of a file that contains a word. Runs without end, as a thread.",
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
- To watch two files, or for two words, make two threads with the same plugin.

## Staying connected to a service

Instead of asking a service again and again, a plugin can stay connected to it and be told when
something happens. Many chat services offer this, as a *websocket*: both sides can send the
other a text at any time. Only the plugin of a thread can use these functions.

| Function | Result |
|---|---|
| `ws_open(address [, headers])` | Opens a connection and returns its number. The address begins with `wss://`. It is an error if that fails |
| `ws_read(connection, seconds)` | Waits up to that long for the next message, 3,600 seconds at most, and returns a map; see below |
| `ws_send(connection, text)` | Sends a text. Returns `true`, or `false` if the connection is not open any more |
| `ws_close(connection [, code])` | Closes it, with the code 1000 if you give none |

`ws_read` always returns the same five keys:

| What happened | `timed_out` | `closed` | `text` | `code`, `reason` |
|---|---|---|---|---|
| A message came | `false` | `false` | the message | `0` and empty |
| The time ran out | `true` | `false` | empty | `0` and empty |
| The connection was closed | `false` | `true` | empty | why |

If the thread is being stopped, `ws_read` does not return: the plugin ends there and then, as in
`wait`.

```basic
let ws = ws_open("wss://events.example.com/live")
while true
    let got = ws_read(ws, 60)
    if got["timed_out"] then continue
    if got["closed"] then error("closed with " + str(got["code"]) + " " + got["reason"])
    emit(got["text"])
wend
```

Good to know:

- **A close is told once,** after all messages that came before it. To read on after that is an
  error, so a loop cannot overlook it. `ws_send` is no error then, but returns `false`. So you need
  to deal with a closed connection in one place only, where you read.
- **The code** is the one the service gave, and what it means is for the service to say. `1005`
  means that it gave none, and `1006` that the connection was lost. With `1003`, `1007` and `1009`
  it may be igor that closed it, as it did not accept a message. `reason` then says so.
- **If it cannot be opened,** the plugin ends with that error unless it catches it. igor starts it
  again, but gives up after `max_restarts` times, which takes less than an hour. A plugin that is to
  outlast a longer failure of the network has to catch the error and try again itself, as the
  example below does.
- **Only text.** Most services that use JSON send nothing else. If a binary message comes, igor
  closes the connection with the code `1003`.
- **Heartbeats.** igor answers the pings of the protocol itself. Many services want a message of
  their own every so often as well. Do not send that when `ws_read` runs out of time: as long as
  messages keep coming, it never does. Work out when the next one is due, and wait until then, with
  `ws_read(ws, due - timestamp())`. A time below zero counts as zero. For intervals of less than some
  seconds, use `timestamp_exact()`, which has fractions of a second.
- **Read often.** If the plugin does not read, igor keeps up to 1,000 messages, or about as much as
  one message may be long. After that it takes no more and answers no pings until the plugin reads.
- **When the plugin ends,** for whatever reason, igor closes its connections, with the code `1012`,
  which means "restarting". With some services `1000` and `1001` would end the session, so that it
  could not be resumed. To close one that you mean to resume, give another code yourself, such as
  `ws_close(ws, 4000)`.

| Limit | |
|---|---|
| Connections of a thread at a time | 5 |
| Size of a message, in either direction | `http.max_body_bytes`, 1 MB by default. A larger one that comes in closes the connection, with `1009` |
| Time for opening, and for sending a message | `http.timeout_seconds`, 30 by default |

Where a connection may go is decided by the [same rules](sandbox.md#websockets) as for a web
request. For a service that wants a key, see [Secrets](secrets.md#in-a-websocket).

### A plugin that listens to a service

Services differ, but this pattern is common. The service says hello, and how often it wants a
heartbeat. The plugin says who it is, with a token. Events then come with numbers. After an
interruption the plugin gives the number of the last one that it got, and is sent what it missed.
This is for a service that does not exist. For a real one, change the names of the messages and the
codes to what its documentation says.

`workspace/plugins/listen_gateway.bas`:

```basic
function manifest()
    return {
        "name": "listen_gateway",
        "description": "Stay connected to a service and report each message. Runs without end, as a thread.",
        "params": [
            {"name": "address", "description": "Where to connect, beginning with wss://", "required": true},
            {"name": "pause", "type": "number", "description": "Seconds before connecting again, at first; 1 by default"}
        ]
    }
endfunction

function run(args)
    ' How far it has come is kept in the workspace, for when this starts again.
    let notes = "listen_gateway/" + replace(args["address"], "/", "_") + ".json"
    let place = beginning(args["address"])
    if file_exists(notes) then place = json_parse(file_read(notes))
    let first = get(args, "pause", 1)
    let pause = first
    while true
        let before = place["session"] + str(place["seq"])
        place = listen(args["address"], place, notes)
        file_write(notes, json_stringify(place))
        ' If nothing came of it, wait longer each time, up to five minutes.
        if place["session"] + str(place["seq"]) <> before then pause = first
        wait(pause * (1 + rnd()))
        pause = min(pause * 2, 300)
    wend
endfunction

' Nothing has been received yet, or the session is over.
function beginning(address)
    return {"session": "", "seq": 0, "address": address}
endfunction

' Listens for as long as one connection lasts. Returns where to go on.
function listen(home, place, notes)
    let ws = 0
    try
        ws = ws_open(place["address"])
    catch e
        log_write("Cannot connect: " + e)
        place["address"] = home
        return place
    end try
    let beat = 20
    let due = timestamp() + beat
    ' Whether the service has answered the last heartbeat. At first, hello has to come.
    let answered = false
    while true
        if timestamp() >= due then
            if not answered then
                log_write("The service does not answer, so connect again")
                ws_close(ws, 4000)
                return place
            endif
            ws_send(ws, json_stringify({"op": "beat", "seq": place["seq"]}))
            answered = false
            due = timestamp() + beat
        endif

        let got = ws_read(ws, due - timestamp())
        if got["timed_out"] then continue
        if got["closed"] then
            log_write("Closed: " + str(got["code"]) + " " + got["reason"])
            if got["code"] = 4004 then stop_thread("The service does not accept the token gateway_token")
            if got["code"] = 4009 then return beginning(home)
            return place
        endif

        let msg = json_parse(got["text"])
        if msg["op"] = "hello" then
            answered = true
            beat = msg["beat"]
            due = timestamp() + beat
            ws_send(ws, json_stringify(greeting(place)))
        elseif msg["op"] = "beat_ok" then
            answered = true
        elseif msg["op"] = "reconnect" then
            log_write("The service asks to connect again")
            ws_close(ws, 4000)
            return place
        elseif msg["op"] = "event" then
            place = take(msg, place)
            file_write(notes, json_stringify(place))
        endif
    wend
endfunction

' Who this is, and for a session that was interrupted, how far it had come.
function greeting(place)
    if place["session"] = "" then return {"op": "identify", "token": secret("gateway_token"), "want": ["message"]}
    return {"op": "resume", "token": secret("gateway_token"), "session": place["session"], "seq": place["seq"]}
endfunction

' Reports an event, and returns how far this has come with it.
function take(msg, place)
    let data = msg["data"]
    if msg["kind"] = "ready" then
        place["session"] = data["session"]
        place["address"] = data["resume_at"]
    elseif msg["kind"] = "message" then
        ' If this is cut off before the notes are written, the event comes again with the
        ' same id, and igor skips it.
        let took = emit({"text": data["from"] + ": " + data["text"], "id": place["session"] + " " + str(msg["seq"]), "data": data})
        if not took["accepted"] then log_write("Not accepted (" + took["reason"] + "): event " + str(msg["seq"]))
    endif
    place["seq"] = msg["seq"]
    return place
endfunction
```

- **The token** is in `secrets.json`, and the plugin is approved to use it. List its `hosts`. If the
  service names another address for resuming, as here in `resume_at`, that host has to be in the
  list too, or the plugin ends with an error that names the host. If you cannot know it beforehand,
  allow [all hosts under a name](secrets.md#all-hosts-under-a-name), such as `*.example.com`. Or
  leave out the line that keeps `resume_at`.
- **Nothing twice, and nothing lost** as long as the service lets the session be resumed, also when
  `igor-server` is restarted or killed. If it does not, what came in between is lost. To find that,
  a plugin has to ask the service in some other way.
- **A token that is not accepted** ends the thread with `stop_thread`, and that is in your inbox.
- **What a message says comes from others.** That goes for all that a connection brings.

## What is not there yet

- Trying again to send an event.
- Picking up changes to the config without a restart.
