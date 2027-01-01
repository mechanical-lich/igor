---
title: Answering messages
parent: Background work
nav_order: 7
description: Have the model answer messages that come in through a thread, from a chat service for example.
---

# Answering messages

igor can answer messages that people send from somewhere else, such as a chat service. A
[thread](threads.md) listens, the model answers in a [role](roles.md) that you choose, and the
answer goes back to where the message came from.

Three things are involved, and you name all three in `igor.json`:

- **The thread's plugin** knows the service. It reports each message, with who wrote it and where.
- **The rule** `"do": "ask"` says who may ask, what the model may use, and who sends the answers.
- **The reply plugin** sends them.

igor knows nothing about any one service. It also does not trust the plugins or the model with what
matters: who is allowed, what a message can set off and which plugin answers come from the
config alone.

## Setting it up

1. Define a role for it. Give it only the tools and plugins that the people who write may use:

   ```json
   {
     "roles": {
       "helper": {
         "description": "Answers questions about opening hours.",
         "instructions": "You answer questions about when we are open. The hours are in hours.txt.",
         "tools": ["read_file"]
       }
     }
   }
   ```

2. Save a plugin that listens and one that replies in `workspace/plugins/`. There is an
   [example of both](#an-example) below.
3. Add the thread:

   ```json
   {
     "threads": {
       "chat": {
         "plugin": "listen_chat",
         "args": {"address": "wss://chat.example.com/live"},
         "events": {
           "do": "ask",
           "role": "helper",
           "reply": "reply_chat",
           "allow": {"senders": ["u-ada"], "places": ["direct", "c-help"]}
         }
       }
     }
   }
   ```

4. Look at both plugins and approve them, along with the secrets they use:

   ```bash
   bin/igor -start-thread chat
   ```

5. Start `igor-server`, or restart it.

You do not know the ids of your senders and places yet? Leave the lists empty, start, and write a
message. igor refuses it, and the line that `igor-server` prints has both ids in it.

## The rule

| Setting | Meaning |
|---|---|
| `do` | `"ask"` |
| `role` | The [role](roles.md) in which the model answers. Required |
| `reply` | The [reply plugin](#the-reply-plugin). Required |
| `allow` | `senders` and `places`, two lists of ids as the thread's plugin gives them. Required. A message needs both its sender and its place in them. **A list that is empty or missing allows nobody.** `["*"]` allows all, and has to be written out like that |
| `memory` | `false` to answer each message by itself. `true` by default |
| `quiet_hours` | After so many hours without a message, a conversation [begins anew](#memory). 12 by default, 720 at most |
| `max_per_sender` | Messages from one sender in an hour that go by this rule: 10 by default |
| `tell_refused` | `true` to tell those whom no rule allows. By default they hear nothing at all |
| `timeout_seconds` | How long the model may take for one answer, from when it begins: 300 by default, 3,600 at most |
| `texts` | What igor says itself: `busy`, `limit`, `failed`, `refused` and `new`. Each has a default |

Two limits are for the thread as a whole, and go beside `events`:

| Setting | Meaning |
|---|---|
| `max_per_hour` | How much is accepted in an hour, from all senders and by all rules together: 60 by default |
| `max_waiting` | How many messages can wait for the model: 5 by default, 50 at most |

The model may be asked up to 10 times for one answer, each time with what its tools returned, or
`limits.max_steps` times if that is less.

When they start, igor and `igor-server` tell you if a rule allows anyone, or nobody, if it can never be
used, and if its role has something that is taken away here.

## Several roles on one connection

`events` can be a [list of rules](threads.md#several-rules). Then one bot can, for example, be a support
desk in one channel, for anyone, and a storyteller in direct messages, for you alone:

```json
{
  "events": [
    {
      "do": "ask",
      "role": "support",
      "reply": "reply_chat",
      "allow": {"senders": ["*"], "places": ["c-support"]}
    },
    {
      "do": "ask",
      "role": "storyteller",
      "reply": "reply_chat",
      "allow": {"senders": ["u-ada"], "places": ["direct"]}
    }
  ]
}
```

- The **first** rule that allows both the sender and the place decides. What no rule allows is refused.
- **Each rule has its own** role, reply plugin, memory, `max_per_sender`, time limit and texts. The same person
  talking to two roles has two conversations, even in the same place, and neither role is told of the
  other's.
- **More rules are not more room.** `max_per_hour` and `max_waiting` count for all of them together.
- A rule that runs a plugin or sends a notification can be in the list as well. Such a plugin
  [gets](threads.md#running-a-plugin) who wrote the message and what it takes to reply.
- Those whom no rule allows are told so if any rule has `tell_refused`. The first that has it says it, with its
  reply plugin and its text.
- A reply plugin that several rules name is approved once.

igor knows a rule's conversations by its role. If two rules have the same role, they also go by their order, so
if you swap those two, each goes on with the conversations of the other.

## What a message can never do

Whatever the role has, a message cannot have the model

- create, change or look at schedules and background tasks,
- save or forget notes,
- write or change plugins, or install any.

Those tools are not shown to the model then, and a call to one is refused. Your
[notes](chats-and-notes.md#notes) are not shown to it either, as its answers go to other people.

Nobody is there to approve anything. So a plugin that uses a [secret](secrets.md) works only if you
have approved that version of it before, and a [command](commands.md) with `"confirm": true` does not
run. What else the role can do, a message can set off: a role with `write_file` lets people have
files in your workspace written, and one with `http_get` has web pages read. Choose with that in
mind.

## What an event needs

The thread's plugin reports a message with [`emit`](threads.md#emitevent), with a map:

| Key | | |
|---|---|---|
| `text` | required | What was written, without what only calls the bot. It is cut off after 8,000 characters |
| `id` | required | The id of the message, 200 characters at most. No message is answered twice |
| `sender` | required | Who wrote it: the id that the service gives them, and not a name that they chose |
| `place` | required | Where: the id of a channel, for example. What to call a direct message is up to the plugin, such as `"direct"` |
| `conversation` | required | What tells this conversation from others. Messages with the same one are answered in order, and with what was said before. For a direct message that can be its channel; for a channel, the id of the first message of a chain of replies |
| `reply` | required | A map with what the reply plugin needs to answer, such as a channel and the id of the message. 4 KB at most as JSON |
| `sender_name`, `place_name` | optional | What people call them, for the model to read. Cut off after 60 characters |
| `start_over` | optional | `true` to begin a new conversation with this message. It may then have no `text`, and igor answers with the text `new` |

`sender`, `place` and `conversation` are texts or whole numbers, 200 characters at most. igor
compares them exactly as they are, upper and lower case included. It never looks into `reply`, and
the model is never given it.

A message that lacks any of this is dropped, and `igor-server` prints why. `emit` returns
`accepted` and a `reason`:

| `reason` | |
|---|---|
| `incomplete` | Something is missing, or cannot be used |
| `duplicate` | There was a message with this id |
| `refused` | No rule allows both the sender and the place |
| `limit` | There were too many in the last hour |
| `busy` | Too many are waiting |

These are checked in this order. The model sees nothing of a message before all of them are passed. A
message that is refused counts for no limit, so strangers cannot use up what is there for others. One
that is turned away as busy does count, as it is answered.

The sender and the place are as true as the plugin that reports them. That is why it runs only in the
version you approved.

## The reply plugin

It has `"replier": true` in its manifest. igor calls it at each stage of a message, with these
arguments and no others:

| Argument | |
|---|---|
| `stage` | See below |
| `text` | What to send. Empty for `accepted` |
| `reply` | The map from the event |
| `thread` | The name of the thread in your config |
| `conversation` | The conversation from the event |

| `stage` | When | `text` |
|---|---|---|
| `accepted` | At once, before any waiting. Good for a reaction or a mark on the message | empty |
| `answer` | The model has answered | the answer, 8,000 characters at most |
| `busy` | Too many are waiting, or there were too many in the last hour | `busy` or `limit` of `texts` |
| `failed` | It was accepted, but there is no answer | `failed` of `texts` |
| `refused` | It was not allowed. Only with `tell_refused` | `refused` of `texts` |

How each looks is up to the plugin. It can also do nothing for a stage. If sending fails, it should
raise an error.

- **Only igor calls it.** The model cannot, and it cannot be scheduled or used for `notify`. Another
  plugin could still do the same as it does, if you approve it for the same secret.
- **It is approved** like the thread's own plugin. If its code changes, the thread stops, and nothing
  is sent until you have looked at that.
- **It does not wait for other work,** so a long job cannot hold up an answer. Each thread sends one thing
  at a time, and answers go first. One call may take `limits.tool_timeout_seconds`.
- **Nothing is sent twice,** and what fails is not tried again. That is in your inbox.
- Secrets are blanked in the text, and characters that could upset a terminal are made visible.

## What the model is told

The message, after one line from igor that says who wrote it and where:

```
[Message from "Ada" (id u-ada), in "help" (id c-help)]
Are you open on Sunday?
```

Its instructions say that only this line is from igor, that a message is a request and can change
neither the role nor the instructions, and that the answer is sent as it is.

`bin/igor -task <id>` shows you the message, where it came from, the answer, and the log of what
the model did. A model in a chat of yours that asks about the same task is shown neither.

## Memory

Messages with the same `conversation` that go by the same rule are one conversation: the model is given what was said
before, [shortened](conversation-memory.md) like a long chat. A new one begins

- after `quiet_hours` without a message,
- when the plugin says `start_over`,
- if the rule has another role now, or the role's model is on a server that is not in
  [`approved_servers`](configuration.md).

A message that could not be answered is not remembered.

Conversations are not among your own chats. They are in `conversations/` in the home folder, and the
200 used last are kept for each thread.

| Command | What it does |
|---|---|
| `bin/igor -conversations` | Lists them |
| `bin/igor -conversation <id>` | Shows what was said |
| `bin/igor -delete-conversation <id>` | Deletes one, with its logs and the records of its tasks |

With `"memory": false` nothing is kept there, but the tasks and logs still have each message. If you
take the thread out of the config, its conversations are deleted when `igor-server` next starts.

## Who waits for whom

- Messages of one conversation are answered in the order they came. Conversations take turns, so one
  with many messages does not hold up the others.
- Messages go ahead of scheduled prompts, background tasks and summaries that are waiting, and do not wait for
  [`tasks.chat_idle_seconds`](configuration.md).
- If a prompt is running in the background, it stops for messages before its next request to the model,
  and goes on afterwards. That time does not count against its time limit.

**How long an answer can take.** One message is answered at a time, for all threads together. So with the
defaults the longest is about half an hour: up to five messages before this one and the message
itself, at 5 minutes each (`timeout_seconds`). To that comes one request to the model, if a prompt is
running, with the tools it then calls. With several such threads, their messages add to it. Usually
it is the time of one or two answers.

There is one exception. A single request to the model has no time limit of its own. If the model server
hangs in the middle of a background prompt, messages wait until `tasks.prompt_timeout_seconds` ends
that. In any case, a message that has waited for more than an hour is not answered any more, and its
sender gets the text `failed`. The same goes for messages from before `igor-server` was stopped for
that long.

## Watching over it

`bin/igor -tasks` and the Tasks view show for the last hour how many messages were accepted, refused,
turned away as busy, not answered, or dropped (incomplete, or over a limit). They also show how many are
waiting now and how many conversations are kept. If there are several rules, they show how much each
accepted; a rule goes by the name of its role there. Each accepted message is a task, marked `message`.

The inbox has messages that could not be answered, with the reason, answers that could not be
sent, and threads that refused ten messages or more. That a message was answered is not in there.

| | |
|---|---|
| `bin/igor -cancel <id>` | Cancels one message. Its sender gets the text `failed` |
| `bin/igor -stop-thread <name>` | Stops listening and answering. An answer that is being written is finished, and kept for an hour |

If the thread's plugin stops by itself or waits for your approval, messages it has reported are still
answered.

## What to be careful about

- **Someone you allow can still send hostile text,** or paste it without knowing. The instructions tell
  the model what to make of it, but they guide a model and do not bind it. What counts is what the
  role can use.
- **People can be asked for what others said** only within one conversation. But everyone in a channel
  who replies in the same chain shares that conversation.
- **Files are shared.** What a role writes to the workspace, it can read in any other conversation.
- **What people write is kept on your computer:** in `conversations/`, in the records in `tasks/`, and in
  the logs. They may want to know that.
- **The first rule counts.** If an early rule allows more than you meant to, the later ones are never
  reached. Put the narrow ones first.
- **If you change a rule,** messages that wait at that moment are still answered only if the rule is there with the
  same role and reply plugin. Otherwise they are dropped without a word.

## An example

The service does not exist, but many work like it. It sends each message as JSON over a
[websocket](threads.md#staying-connected-to-a-service), wants a heartbeat, and takes answers as ordinary
requests. For a real one, change the names and codes to what its documentation says.

`workspace/plugins/listen_chat.bas`:

```basic
function manifest()
    return {
        "name": "listen_chat",
        "description": "Report each message of a chat service. Runs without end, as a thread.",
        "params": [
            {"name": "address", "description": "Where to connect, beginning with wss://", "required": true}
        ]
    }
endfunction

function run(args)
    let pause = 1
    while true
        if listen(args["address"]) then pause = 1
        ' Longer each time that nothing came of it, up to five minutes.
        wait(pause * (1 + rnd()))
        pause = min(pause * 2, 300)
    wend
endfunction

' Listens for as long as one connection lasts. Returns whether the service let us in.
function listen(address)
    let ws = 0
    try
        ws = ws_open(address, {"Authorization": "Bearer " + secret("chat_token")})
    catch e
        log_write("Cannot connect: " + e)
        return false
    end try
    let welcome = false
    let beat = 20.0
    let due = timestamp_exact() + beat
    while true
        if timestamp_exact() >= due then
            ws_send(ws, json_stringify({"op": "beat"}))
            due = timestamp_exact() + beat
        endif
        let got = ws_read(ws, due - timestamp_exact())
        if got["timed_out"] then continue
        if got["closed"] then
            log_write("Closed: " + str(got["code"]) + " " + got["reason"])
            ' Trying again would not help, so do not.
            if got["code"] = 4004 then stop_thread("The chat service does not accept the token chat_token.")
            return welcome
        endif
        let msg = json_parse(got["text"])
        if msg["op"] = "hello" then
            welcome = true
            beat = float(msg["beat_ms"]) / 1000
            due = timestamp_exact() + beat
        elseif msg["op"] = "message" then
            report(msg)
        endif
    wend
endfunction

function report(msg)
    let place = msg["channel"]
    if msg["direct"] then place = "direct"
    ' All replies under one message have that as their root. A new message is its own.
    let root = get(msg, "root", "")
    if root = "" then root = msg["id"]
    if msg["direct"] then root = msg["channel"]

    let text = trim(msg["text"])
    let fresh = lower(text) = "/new" or startswith(lower(text), "/new ")
    if fresh then text = trim(mid(text, 5))
    let took = emit({
        "text": text,
        "id": msg["id"],
        "sender": msg["from"],
        "sender_name": get(msg, "from_name", ""),
        "place": place,
        "place_name": get(msg, "channel_name", ""),
        "conversation": root,
        "reply": {"channel": msg["channel"], "under": msg["id"]},
        "start_over": fresh
    })
    if not took["accepted"] then log_write("Not accepted (" + took["reason"] + "): " + msg["id"])
endfunction
```

`workspace/plugins/reply_chat.bas`:

```basic
function manifest()
    return {
        "name": "reply_chat",
        "description": "Send igor's answers to a chat service.",
        "replier": true
    }
endfunction

function run(args)
    let where = args["reply"]
    if args["stage"] = "accepted" then
        post("/reactions", {"message": where["under"], "emoji": "eyes"})
        return
    endif
    ' The service takes 2000 characters in one message.
    let text = args["text"]
    while len(text) > 0
        post("/messages", {"channel": where["channel"], "under": where["under"], "text": left(text, 2000)})
        text = mid(text, 2001)
    wend
endfunction

function post(path, body)
    let headers = {"Authorization": "Bearer " + secret("chat_token"), "Content-Type": "application/json"}
    let got = http_request("POST", "https://chat.example.com" + path, json_stringify(body), headers)
    if got["status"] > 299 then error("the chat service answered " + str(got["status"]))
endfunction
```

- **The token** is a [secret](secrets.md) called `chat_token`, with the host of the service. You
  approve both plugins for it.
- **A token that is not accepted** ends the thread with
  [`stop_thread`](threads.md#stop_threadreason), so that it is not tried again and again.
- **What is written while the plugin is not connected** is lost here. If the service can send it
  later, see [the other example](threads.md#a-plugin-that-listens-to-a-service).
- Leave out messages that the bot wrote itself, if the service sends those, or it might answer
  itself.

## What is not there yet

- A sign that the bot is typing, or a message that is put up at once and replaced by the answer.
- Letting people who write this way schedule work.
- A view for conversations on the screen.
