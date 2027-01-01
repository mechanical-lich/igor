---
title: Publishing plugins
parent: Plugins
nav_order: 6
description: Make a repository of plugins and libraries that others can install from.
---

# Publishing plugins

A repository of plugins is a folder with a certain layout, served over `https`. A public
repository on GitHub will do. Others then [install](installing.md) from it by its address,
or add it as a source.

## Layout

```
index.json
plugins/
  discord_notify/
    discord_notify.bas
    README.md
libs/
  discord/
    discord.bas
    discord.json
    README.md
```

- Every plugin has a folder in `plugins/`, and every library one in `libs/`, also if there is
  only one.
- The folder, the file and the name in the manifest are the same.
- `README.md` is optional. Those who install can read it first, so say what it does, which
  secret it needs and where to get that.
- Anything else in a folder is ignored and not installed.
- A library needs its [manifest](libraries.md#writing-one), and all of its functions have to
  begin with its name and `_`.
- A plugin lists every library it imports under `requires`, and those libraries have to be in
  the same repository. igor does not look for them elsewhere.

## Versions

A library has a version in its manifest. Give a plugin one too:

```basic
return {
    "name": "discord_notify",
    "version": "1.0",
    "description": "Send a message to my Discord channel.",
    "requires": {"discord": "1.0"}
}
```

It has two or three numbers, and [the same rules](libraries.md#requirements) apply: raise
the first number for a change that others have to adapt to. A plugin without a version can be
installed, and is shown as having none. Raise the version with every change, as `-update`
goes by it.

A repository has one version of each item. To keep earlier ones, set a tag: they can be
installed from `https://github.com/OWNER/REPOSITORY/tree/TAG`.

## Secrets

The name of a secret has to be written out in a plugin, so your users need one of that name.
Say in the README what it is for. If a library takes the name as an argument, describe the
secret under [`needs`](libraries.md#what-it-needs-from-you) in its manifest. igor makes
the entry for `secrets.json` from that, for the user to fill in. Give the argument the same
name as the `role`, so that igor knows which one is meant if there are several.

## Writing index.json

In the repository, or with its folder at the end:

```bash
igor -index
```

This loads every item as igor loads a workspace, but with no network, secrets or commands,
and writes `index.json`. If anything is wrong it writes nothing and lists all of it: a plugin
that does not load, a folder whose name does not match its file, a function that breaks the
naming rule, a library that is not required or not there. It also prints warnings, which do not
stop it.

Run it after every change, and commit `index.json` with the change. The same files always give
the same `index.json`, byte for byte, so a check can compare them. This fails if they do not
match:

```bash
igor -index -check
```

As a workflow for GitHub Actions, in `.github/workflows/index.yml`:

```yaml
on: [push, pull_request]
jobs:
  index:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: "1.26"
      - run: go run github.com/mechanical-lich/igor/cmd/igor@latest -index -check
```

The fingerprints are of the exact bytes. If git changes line endings on your computer, they do
not match what is served. This in `.gitattributes` prevents it:

```
* -text
```

GitHub can go on serving the old version of a file for some minutes after a push. An install
is refused in that time if the list and the files do not match.

## The format of index.json

`igor -index` writes the file, so you need this only for a tool of your own.

```json
{
  "format": 1,
  "items": [
    {
      "kind": "library",
      "name": "discord",
      "version": "1.0",
      "description": "Send messages to a Discord channel.",
      "needs": {
        "secrets": [
          {
            "role": "webhook",
            "description": "The address of a webhook",
            "address": true
          }
        ]
      },
      "readme": true,
      "files": {
        "README.md": "5f0c…64 digits",
        "discord.bas": "a41b…64 digits",
        "discord.json": "09e7…64 digits"
      }
    },
    {
      "kind": "plugin",
      "name": "discord_notify",
      "version": "1.0",
      "description": "Send a message to my Discord channel.",
      "flags": [
        "notifier"
      ],
      "requires": {
        "discord": "1.0"
      },
      "uses": {
        "secrets": [
          "discord_alerts"
        ]
      },
      "readme": false,
      "files": {
        "discord_notify.bas": "c3d2…64 digits"
      }
    }
  ]
}
```

| Field | Meaning |
|---|---|
| `format` | `1`. igor refuses a higher number, and says that a newer igor is needed |
| `items` | All items: the libraries and then the plugins, each sorted by name |

For each item:

| Field | Meaning |
|---|---|
| `kind` | `plugin` or `library` |
| `name` | Its name. A plugin's has letters, digits, `_` and `-`, 64 at most. A library's has small letters, digits and `_`, begins with a letter and has 40 at most |
| `version` | From its manifest. Left out for a plugin that has none |
| `description` | From its manifest |
| `flags` | `notifier` for a [notification plugin](notifications.md), `replier` for a [reply plugin](answering-messages.md#the-reply-plugin). Left out if there are none |
| `requires` | The libraries it requires, each with the lowest version. Left out if there are none |
| `uses` | `secrets` and `commands`: the names of those that the code uses. Left out if there are none |
| `needs` | For a library, `needs` from its manifest. Left out if there is none |
| `readme` | Whether there is a `README.md` |
| `files` | The files by name, each with the SHA-256 of its bytes in 64 small hexadecimal digits. Only `<name>.bas`, for a library `<name>.json`, and `README.md` are allowed |

The path of a file is not in the list. It follows from the kind and the name:
`plugins/<name>/` or `libs/<name>/`.

The plugin of a [thread](threads.md) has no mark in its manifest, so it has no flag either. Say in its
description that it runs without end, as a thread.

igor ignores fields and flags that it does not know. It refuses the whole list if an item has a name or a
file that is not allowed, is there twice, or lacks a fingerprint. The list may be 4 MB
large and have 5000 items.

What igor shows to somebody who installs is read from the code. From the list it takes only
the names, the fingerprints and the version, and it refuses an item whose code gives another
version.
