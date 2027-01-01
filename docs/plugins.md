---
title: Plugins
nav_order: 6
description: Write a tool for igor in Mechanical Basic.
---

# Plugins

A plugin is a `.bas` file in `workspace/plugins/`. It defines two functions:

```basic
function manifest()
    return {
        "name": "word_count",
        "description": "Count the words in a workspace file.",
        "params": [
            {"name": "path", "type": "string", "description": "File to count", "required": true}
        ]
    }
endfunction

function run(args)
    let text = file_read(args["path"])
    return len(split(trim(text), " "))
endfunction
```

- `manifest()` returns the tool's name, a description for the model, and its
  parameters. `type` is a JSON schema type, or an array of them if several are
  accepted, and defaults to `string`.
- `manifest()` can also have a `"version"`, such as `"1.0"`. It is only of use if you
  [publish](publishing.md) the plugin.
- `run(args)` receives the arguments as a map and returns the result. Strings
  are passed to the model as they are; arrays and maps are sent as JSON.
  Anything the plugin `print`s is included before the return value.

## Loading and warnings

Plugins are rescanned on every step, so a new or edited file can be run
immediately. If a plugin fails to load, the error, with the offending line, is
reported to the model alongside the result of the tool call that wrote it.

A plugin that loads can still draw a warning. igor runs Mechanical Basic's
lint over each new or edited plugin, which flags code that runs without an
error but often does the wrong thing: a `let` inside a `for` loop that
re-declares an outer variable, the result of a function such as `push` or
`sort` being thrown away, dividing two whole numbers, and an `if` with a
statement after `then` that is later closed by an `endif`. Warnings are
reported to the model once, when the file is written.

## Shared code

Shared code goes in `workspace/plugins/lib/<name>.bas` and is loaded with
`import "name"`. Files there are not tools themselves. Editing one reloads the
plugins that import it.

With a manifest beside it, such a script is a library with a version, which the model
knows of and plugins can require. See [Libraries](libraries.md).

## Notification plugins

A plugin with `"notifier": true` in its manifest can be used by `igor-server` to send you
the results of scheduled work, for example to a chat service. See
[Notifications](notifications.md) for what it is given, and for two to copy.

## Reply plugins

A plugin with `"replier": true` in its manifest sends the answers to messages that people write to
igor. Only `igor-server` calls it. See [Answering messages](answering-messages.md#the-reply-plugin).

## Plugins by others

igor can [install](installing.md) plugins and libraries from the official repository or from
any other that you name.

## Next

- [Functions for plugins](plugin-functions.md): what a script can call.
- [Libraries](libraries.md): code that several plugins share.
- [Installing plugins](installing.md): getting them from others, updating and removing.
- [Publishing plugins](publishing.md): making a repository of your own.
- [Notifications](notifications.md): sending results to Discord, Slack or elsewhere.
- [Secrets](secrets.md): using a key or token in a plugin.
- [Commands](commands.md): running a program that you have defined.
- [The sandbox](sandbox.md): what a script can and cannot reach.
