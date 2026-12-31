---
title: Libraries
parent: Plugins
nav_order: 4
description: Code that several plugins share, with a version and a manifest.
---

# Libraries

A library is a script with functions that plugins load with `import`. igor runs plugins,
and a library is what they are built from: how to talk to Discord belongs in a library, and
a plugin that posts your report there is then a few lines.

A library is `workspace/plugins/lib/<name>.bas`. It is never a tool itself. Beside it there
can be a manifest, `<name>.json`, which gives it a version, tells the model about it, and
lets plugins pass it the name of a secret. Without a manifest the script can be imported
all the same, and igor knows nothing more about it.

To see the ones you have, what uses them and what is wrong with them:

```bash
bin/igor -libraries
```

Two complete libraries to copy, for Discord and Slack, are in
[Notifications](notifications.md#a-plugin-for-discord).

igor can also [install](installing.md) libraries that others wrote, on their own or with a
plugin that needs them. To offer yours, see [Publishing plugins](publishing.md).

## Using one

```basic
import "discord"

function manifest()
    return {
        "name": "disk_alert",
        "description": "Tell me on Discord if a disk is nearly full.",
        "requires": {"discord": "1.0"}
    }
endfunction

function run(args)
    discord_send("discord_alerts", "Disk", "95% full")
    return "sent"
endfunction
```

`import` goes at the top of the plugin, outside the functions. `requires` is explained
[below](#requirements).

You need not do this yourself. The model's instructions tell it to use a library that does
part of the job. They have a line for each one with a manifest, which shows how its
functions are called, up to five of them, and a tool, `describe_library`, gives the
details. Without such a library there is none of this. It costs about 310 tokens in every
request, and some 20 more for each small library.

If a [secret](secrets.md) is for a library, name the library in what you write about the
secret, as in "Webhook of my alerts channel in Discord". The model is then shown the
function to use with that secret, as long as only one library fits.

## Writing one

The code, `plugins/lib/greetings.bas`:

```basic
function greetings_hello(name)
    return "Hello, " + name + "!"
endfunction
```

Its manifest, `plugins/lib/greetings.json`:

```json
{
  "name": "greetings",
  "version": "1.0",
  "description": "Friendly words.",
  "functions": [
    {
      "name": "greetings_hello",
      "description": "Greet somebody.",
      "params": [
        {"name": "name", "description": "Who to greet"}
      ],
      "returns": "the greeting, as text"
    }
  ]
}
```

| Field | Meaning |
|---|---|
| `name` | The name of the file, without `.json`: small letters, digits and `_`, beginning with a letter |
| `version` | Two or three numbers, such as `1.0` or `1.0.2` |
| `description` | One line on what it is for. The model sees about 100 characters of it |
| `functions` | The functions that others are to use |
| `requires` | Optional. Other libraries it needs, as for a [plugin](#requirements) |
| `needs` | Optional. What you have to provide, see [below](#what-it-needs-from-you) |

For each function:

| Field | Meaning |
|---|---|
| `name` | It has to begin with the name of the library and `_` |
| `description` | What it does |
| `params` | Its arguments, all of them, with the names and the order they have in the code. Each has a `name` and a `description`. A `type`, such as `array`, and `"secret": true` are optional; see [Passing the name of a secret](#passing-the-name-of-a-secret) |
| `returns` | Optional. What it returns |

The manifest is a file and not a `manifest()` function, as that would clash with the
plugin's own. If a file `<name>.json` beside a library is not a manifest, igor says so and
the library cannot be used, so keep other data somewhere else.

igor compares the manifest with the code each time either changes. If something is wrong,
the library cannot be used until it is put right, nor can a plugin that imports it. The
error says all that is wrong at once, and the model is told like you are.

### Names

Everything a plugin imports ends up in one set of names, together with the plugin's own
functions. That is why a library's functions begin with its name: `discord_send`, not
`send`. Functions that are only for the library itself should do so as well, although they
need not be in the manifest. igor warns you if they do not.

If a name is there twice, one of the two is used everywhere, also inside the library that
has the other: the plugin's own, or else that of the library imported first. igor warns
whoever wrote the plugin. If a manifest lists the function, it is an error and the plugin
does not load.

## Requirements

A plugin says in its manifest which libraries it needs:

```basic
"requires": {"discord": "1.2", "words": ""}
```

| Written | Met by |
|---|---|
| `"1.2"` | 1.2 or later, but not 2.0 |
| `"1.2.3"` | 1.2.3 or later, but not 2.0 |
| `""` or `"*"` | Any version, also a library without a manifest |

So when you change a library, raise its version. Raise the first number if plugins that use
it may have to be changed, for example because an argument was added or a function is gone.
Otherwise raise the second, or the third for a repair.

A plugin whose needs are not met does not load, and the error says which library, what is
needed and what there is. It also does not load if it requires a library that it does not
import. If it imports a library with a manifest and does not require it, it works, but
draws a warning.

There is one version of each library in a workspace. If one plugin needs `1.x` and another
`2.x`, one of them does not load, whichever you have, and its error names the other.

Libraries can require libraries, with the same rules. Two libraries with a manifest cannot
need each other.

## Passing the name of a secret

A library cannot know what you called your [secret](secrets.md), so the plugin gives it the
name. The manifest marks that argument:

```json
{"name": "webhook", "secret": true, "description": "The secret that holds the address"}
```

In the library, the argument can then be used in place of a name in quotes: in
`secret(webhook)`, or as the fifth argument of `http_request`.

Whoever calls the function has to write the name out in quotes:
`discord_send("discord_alerts", title, text)`. That is how igor can still tell, by reading
the code, which secrets a plugin uses, and ask you. A plugin that passes anything else does
not load. In another library it can also be an argument that is marked in the same way
there, so the name always is written out somewhere in the end.

All the [protections](secrets.md#what-protects-a-secret) are as for any plugin. You approve
the plugin with the code and the manifests of its libraries, and are asked again if any of
them changes. A library that returns or prints the value of a secret draws the same warning
as a plugin that does.

## What it needs from you

```json
"needs": {
  "secrets": [
    {"role": "webhook", "address": true, "description": "The address of a webhook"}
  ]
}
```

`role` is a word for what the secret is to the library, not its name, which is yours to
choose. `address`, `query` and `hosts` are optional, and mean the same as in
[`secrets.json`](secrets.md#settings). igor uses this to tell what is missing: in
`-libraries`, to the model, and in the error of a plugin that names a secret you do not
have. It does not check your secrets against it.

## Limits

- A version is what the manifest says. igor does not notice that the code was changed
  without a new one, although a plugin that uses a secret needs your approval again.
- The code of a library is not checked for likely mistakes, as a plugin's is, apart from
  what it does with secrets once a plugin imports it.
- A library that does not load for another reason than its manifest, such as an error in
  code outside its functions, shows only in the plugins that import it.
