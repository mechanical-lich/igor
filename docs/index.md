---
title: Home
nav_order: 1
description: igor connects a chat model to tools written in Mechanical Basic.
permalink: /
---

# igor

igor is a small agent harness for your terminal. It connects a chat model, on your own
machine or hosted, to a set of tools. Every tool is a plugin written in
[Mechanical Basic](https://github.com/mechanical-lich/mechanical-basic), and the model
can write new ones for itself while it works.

[Get started](getting-started.md){: .btn .btn-primary }
[View on GitHub](https://github.com/mechanical-lich/igor){: .btn }

## What it does

- **Answers questions about your files.** Put them in the workspace and ask.
- **Builds its own tools.** When no tool fits, the model writes a plugin, tests it and
  keeps it for next time.
- **Works while you are away.** `igor-server` runs plugins and prompts on a schedule, and
  the results wait in your [inbox](inbox.md) or are [sent](notifications.md) to a service
  such as Discord or Slack.
- **Stays in its folder.** Plugins can read and write one folder, the workspace, and
  nothing else on disk. See [The sandbox](sandbox.md). The only way out is a
  [command](commands.md) that you define yourself.
- **Asks first.** You approve every schedule, and every plugin that uses a
  [secret](secrets.md), unless you turn that off.

## How it works

1. You send a message.
2. igor sends the conversation and the list of tools to the model.
3. If the model asks for a tool, igor runs that plugin and sends the result back.
4. Steps 2 and 3 repeat until the model answers without asking for a tool.

Plugins never get direct access to the machine. The only things a script can do are what
igor registers into the interpreter, such as its file and HTTP functions, and those
enforce the sandbox rules in Go. That includes running the commands you have defined, if
any, and no others.

## Quick start

You need Go 1.26 or newer, and a server with a chat model that supports tool calling, such
as [Ollama](https://ollama.com). In a checkout of the repository:

```bash
make build
cp igor.example.json igor.json
```

Set `base_url` and `name` in the `model` section of `igor.json`, then start igor:

```bash
bin/igor
```

[Getting started](getting-started.md) goes through this step by step.

## Find your way

| I want to | Read |
|---|---|
| Learn the views and keys | [The screen](screen.md) |
| See every flag | [The command line](command-line.md) |
| Change a setting | [Configuration](configuration.md) |
| Switch between models | [Model profiles](model-profiles.md) |
| Use igor for one purpose, with fewer tools | [Roles](roles.md) |
| Have something run every morning | [Background work](background-work.md) |
| Get results in Discord or Slack | [Notifications](notifications.md) |
| Be told as soon as something happens | [Threads](threads.md) |
| Let people ask igor from a chat service | [Answering messages](answering-messages.md) |
| Write a plugin myself | [Plugins](plugins.md) |
| Share code between plugins | [Libraries](libraries.md) |
| Install a plugin somebody else wrote | [Installing plugins](installing.md) |
| Offer my plugins to others | [Publishing plugins](publishing.md) |
| Give a plugin an API key | [Secrets](secrets.md) |
| Let igor check on a server | [Commands](commands.md) |
| Find out why something failed | [Troubleshooting](troubleshooting.md) |
| Compare models with numbers | [Measuring reliability](evaluating.md) |
