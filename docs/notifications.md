---
title: Notifications
parent: Background work
nav_order: 5
description: Send the results of scheduled work to Discord, Slack or another service.
---

# Notifications

The [inbox](inbox.md) shows what scheduled and background work produced, but only when
you open igor. `igor-server` can also send it somewhere else, such as a channel in
Discord or Slack.

It does that through a notification plugin: an ordinary [plugin](plugins.md) in your
workspace that sends a text to one service. igor comes with none. Copy one of the two
[below](#a-plugin-for-discord), or ask igor to write one for the service you use.

## Setting one up

This sends results to a Discord channel. For another service, only the plugin and the
address are different.

1. In Discord, make a webhook for the channel, in its settings under Integrations, and
   copy the address.
2. Put the address in `secrets.json` in igor's home folder. Whoever has it can post in
   your channel, so do not put it in the workspace or type it in a chat. See
   [Secrets](secrets.md) if you do not have the file yet.

   ```json
   {
     "discord_alerts": {
       "description": "Webhook of my alerts channel in Discord",
       "value": "https://discord.com/api/webhooks/...",
       "address": true
     }
   }
   ```

3. Save the three files of the [plugin for Discord](#a-plugin-for-discord) in
   `workspace/plugins` in the home folder.
4. Try it. igor asks first whether the plugin may use the secret:

   ```bash
   bin/igor -notify-test discord_notify
   ```

5. Ask for it when you schedule something: "every morning at 8, tell me what is new in
   logs/auth.log, and send it to Discord". The question about the schedule says where the
   results go.

To have everything sent without asking each time, set a default in `igor.json` and
restart `igor-server`:

```json
{
  "tasks": {
    "notify": "discord_notify"
  }
}
```

The default is for all schedules and background tasks that name no plugin of their own,
also those you made before. To keep one of them out of it, ask igor to send nothing for
that job, or change it:

```bash
bin/igor -task <id> -set-notify none
```

In the same way you can give the name of another plugin, or `default`. That works for a
schedule, and for a task that has not finished.

## What is sent, and when

| What happened | `status` | What the text is |
|---|---|---|
| A run finished | `done` | The summary if there is one, otherwise what the plugin returned or the model answered, up to 8,000 characters |
| A run failed | `failed` | The error, up to 1,000 characters |
| `igor-server` paused a schedule | `paused` | Why, up to 1,000 characters, and how to resume it. Once for each pause |

A longer text is cut off, with a line that says so and how to see all of it. Secrets are
blanked in it, and characters that could upset a terminal are made visible.

Nothing is sent for a run that has nothing to report, or that was cancelled. The plugin of
the run decides whether there is something to report, in the way described in
[Collecting, then summarizing](summaries.md). It works without a summary too: a
scheduled plugin that returns `{"notify": false}` is quiet, and one that returns
`{"notify": true, "text": "Disk 95% full"}`, or just that text, has `Disk 95% full` sent
and not the map around it. So a check that runs every hour need not send "all is well"
every hour.

If a schedule is paused because it failed several times in a row, you get a message for
the last failure and one for the pause.

## Messages during a long job

The table above is about runs that are over. A plugin that works for a while can also say
how it is going, by calling `notify`:

```basic
function run(args)
    notify("Backup started")
    ' ... long work ...
    notify("Half way: 40 of 80 files done")
    return "Backup finished: 80 files, 2.1 GB"
endfunction
```

Each message is sent straight away, to where the results of that job go. The plugin does
not say where that is, and needs no approval for it. If the results go nowhere, nor do the
messages.

The result is still sent at the end, and so is a failure, which a plugin could not tell you
of itself. A plugin that has said everything with `notify` returns `{"notify": false}`,
which means that there is nothing more to report.

`notify` returns `true` if the message was sent and `false` if not. A message that could
not be sent does not stop the job, and is not tried again. It is on the record of the run,
as "Messages" in `bin/igor -task <id>`, and in the inbox once the run is over.

- One run may send 10 messages, or as many as `tasks.max_progress_messages` allows. Those
  after that are dropped, and the record says how many. For a prompt, all the plugins it
  uses count together.
- A job may take ten minutes, or what `tasks.plugin_timeout_seconds` says, unless its
  schedule has [a time limit of its own](schedules.md#how-long-a-run-may-take). The plugin waits
  while a message is sent, which does not count towards that. A notification plugin has only
  `limits.tool_timeout_seconds`, so a service that does not answer cannot hold up a job for
  long.
- If `igor-server` is killed during a run, the messages it had not come to are never sent,
  as the run is not started again. For one that was on its way the record says that it may
  or may not have arrived. No message is sent twice.
- With a summary, messages are sent as the plugin wrote them. The model has no part in it.
- When igor runs a plugin in a chat or with `-p`, there is no job. Its messages then go to
  the default in `tasks.notify`, if there is one and it needs no approval that it does not
  have. Otherwise they are not sent, and the result of the plugin says so.
- A notification plugin cannot use `notify` itself.

## The plugin

A notification plugin has `"notifier": true` in its manifest. igor calls its `run` with
these arguments, which it does not declare. All are text and always there:

| Argument | What it is |
|---|---|
| `title` | A heading, such as `Sales report` or `Sales report failed` |
| `text` | What there is to say |
| `status` | `done`, `failed`, `paused`, `progress` for a [message during a run](#messages-during-a-long-job), or `message` if it is not about a run |
| `id` | The id of the task, or of the schedule if it was paused. Empty in a chat |
| `job` | The title of the task or schedule. Empty in a chat |
| `time` | When it happened, such as `2026-12-24T08:00:03-05:00` |

It must raise an error, with `error("...")`, if the service did not accept the message.
`http_request` does not do that by itself: look at the status it returns. What the plugin
returns does not matter.

It can declare further parameters of its own, but none that are required, as igor would
not know what to give. Such a plugin does not load, and the error says why.

igor can use it in a chat as well, for "send me that on Discord". It then gives a text and,
if it likes, a title. `status` is `message`, and the rest is filled in.

### A plugin for Discord

This is a [library](libraries.md), which knows how to talk to Discord, and a small plugin
that uses it. Any other plugin of yours can use the library as well. There are three files.

`workspace/plugins/lib/discord.bas`:

```basic
' Sends a message through a webhook. webhook is the name of the secret with its address.
function discord_send(webhook, title, text)
    if title <> "" then text = "**" + title + "**\n" + text
    ' Discord accepts 2000 characters. This leaves some room.
    if len(text) > 1900 then text = left(text, 1900) + "\n... (cut off)"
    ' With no mentions allowed, a text with @everyone in it alerts nobody.
    let body = json_stringify({"content": text, "allowed_mentions": {"parse": []}})
    let reply = http_request("POST", "", body, {"Content-Type": "application/json"}, webhook)
    if reply["status"] < 200 or reply["status"] > 299 then
        error("Discord answered " + str(reply["status"]) + ": " + left(reply["body"], 300))
    endif
    return true
endfunction
```

`workspace/plugins/lib/discord.json`:

```json
{
  "name": "discord",
  "version": "1.0",
  "description": "Send messages to a Discord channel.",
  "functions": [
    {
      "name": "discord_send",
      "description": "Send a message through a webhook. It alerts nobody, whatever it says, and is cut off after 1900 characters. Raises an error if Discord does not accept it.",
      "params": [
        {"name": "webhook", "secret": true, "description": "The secret that holds the address of the webhook"},
        {"name": "title", "description": "A heading, or \"\" for none"},
        {"name": "text", "description": "What to send; Discord's Markdown works"}
      ],
      "returns": "true"
    }
  ],
  "needs": {
    "secrets": [
      {"role": "webhook", "address": true, "description": "The address of a webhook, from the settings of the channel under Integrations"}
    ]
  }
}
```

`workspace/plugins/discord_notify.bas`:

```basic
import "discord"

function manifest()
    return {
        "name": "discord_notify",
        "description": "Send a message to my Discord channel.",
        "notifier": true,
        "requires": {"discord": "1.0"}
    }
endfunction

function run(args)
    discord_send("discord_alerts", args["title"], args["text"])
    return "sent"
endfunction
```

The entry in `secrets.json` is the one under [Setting one up](#setting-one-up). The plugin
is where its name is written, so for a second channel, copy only the plugin, and give it
another name and another secret.

### A plugin for Slack

Make an app for your workspace on Slack's site, turn on incoming webhooks for it and add
one for the channel.

```json
{
  "slack_alerts": {
    "description": "Webhook of my alerts channel in Slack",
    "value": "https://hooks.slack.com/services/...",
    "address": true
  }
}
```

`workspace/plugins/lib/slack.bas`:

```basic
' Slack gives these three a meaning of their own, such as <!channel>.
function slack_plain(text)
    return replace(replace(replace(text, "&", "&amp;"), "<", "&lt;"), ">", "&gt;")
endfunction

' Sends a message through a webhook. webhook is the name of the secret with its address.
function slack_send(webhook, title, text)
    ' Slack advises no more than 4000 characters in a message.
    if len(text) > 3500 then text = left(text, 3500) + "\n... (cut off)"
    text = slack_plain(text)
    if title <> "" then text = "*" + slack_plain(title) + "*\n" + text
    let body = json_stringify({"text": text})
    let reply = http_request("POST", "", body, {"Content-Type": "application/json"}, webhook)
    if reply["status"] <> 200 then
        error("Slack answered " + str(reply["status"]) + ": " + left(reply["body"], 300))
    endif
    return true
endfunction
```

`workspace/plugins/lib/slack.json`:

```json
{
  "name": "slack",
  "version": "1.0",
  "description": "Send messages to a Slack channel.",
  "functions": [
    {
      "name": "slack_send",
      "description": "Send a message through an incoming webhook. It alerts nobody, whatever it says, and is cut off after 3500 characters. Raises an error if Slack does not accept it.",
      "params": [
        {"name": "webhook", "secret": true, "description": "The secret that holds the address of the webhook"},
        {"name": "title", "description": "A heading, or \"\" for none"},
        {"name": "text", "description": "What to send, as plain text"}
      ],
      "returns": "true"
    }
  ],
  "needs": {
    "secrets": [
      {"role": "webhook", "address": true, "description": "The address of an incoming webhook, from the Slack app that you made for your workspace"}
    ]
  }
}
```

`workspace/plugins/slack_notify.bas`:

```basic
import "slack"

function manifest()
    return {
        "name": "slack_notify",
        "description": "Send a message to my Slack channel.",
        "notifier": true,
        "requires": {"slack": "1.0"}
    }
endfunction

function run(args)
    slack_send("slack_alerts", args["title"], args["text"])
    return "sent"
endfunction
```

## Approval

A notification plugin that uses a secret needs your approval, like
[any other](secrets.md). igor asks when you schedule something that uses it, as there is
nobody to ask when it runs. If the plugin is changed after that, it sends nothing until
you have approved the new version: it is in your inbox, or use `bin/igor -approve`.

Changing a notification plugin does not pause the schedules that use it. If it uses no
secret, the new version is used without asking.

## If sending fails

The run is not affected: it is still done, and its result is in the inbox as always.
That the notification failed is on the record of the run, where `bin/igor -task <id>`
shows it, and in the inbox. You are not sent a message about it, and it does not count
as a failure of the schedule. igor does not try again.

If `igor-server` stops after a run and before its notification, that is sent when the
server starts again. If it is killed while the plugin is sending, nobody can tell whether
the message arrived. It is then not sent again, and the inbox says so. So a message
never comes twice, and one that may be missing is always in the inbox.

## Limits

- At the end of a run, notification plugins run with the scheduled plugins, one at a time and with the same
  time limit, `limits.tool_timeout_seconds`. One that is slow holds up the next plugin, but
  no prompt. A long prompt does not hold them up either, unless it is changing that very
  plugin.
- Messages are not collected: each run sends its own.
- A message goes to one plugin. To reach two places, write one that sends to both.
- igor does not read replies.
- What is sent leaves your computer. That includes errors and whatever the plugin or the
  model wrote. Choose `none` for work whose results should not.
