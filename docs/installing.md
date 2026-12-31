---
title: Installing plugins
parent: Plugins
nav_order: 5
description: Get plugins and libraries that other people wrote, update them and remove them.
---

# Installing plugins

igor can get [plugins](plugins.md) and [libraries](libraries.md) that other people wrote
from a repository on the web, or from a folder on this computer:

```bash
bin/igor -install discord_notify
```

It works everything out first, shows you what it would do, and writes nothing until you
type `yes`. To make a repository of your own, see [Publishing plugins](publishing.md).

## Where plugins come from

A **source** is a repository that igor looks in when you give it a name. One is built in,
called `official`: [igors-bookshelf](https://github.com/mechanical-lich/igors-bookshelf).
All others are third-party sources, and only you can add one:

```bash
bin/igor -add-source friends https://github.com/someone/their-plugins
```

To see all sources and what they have:

```bash
bin/igor -sources
```

To take one out again. What you installed from it stays:

```bash
bin/igor -remove-source friends
```

The sources are in the [config](configuration.md#plugin-sources), where you can edit them
as well. `-add-source` and `-remove-source` change only that entry in the file. All the
rest stays as you wrote it.

### Addresses

| Address | What it is |
|---|---|
| `https://github.com/OWNER/REPOSITORY` | A repository on GitHub, on its default branch |
| `https://github.com/OWNER/REPOSITORY/tree/REF` | The same on a branch, or at a tag or a commit |
| `https://github.com/OWNER/REPOSITORY/tree/REF/plugins/NAME` | The folder of one plugin in it. For a library it is `libs/NAME` |
| Any other `https://` address | The place where `index.json` is, used as it is. With `/plugins/NAME` or `/libs/NAME` at the end it is the folder of one item |
| `./folder`, `../folder`, `/folder`, `~/folder` | A folder on this computer |

GitHub addresses of other kinds, such as that of a single file, are refused, as are `http`
addresses and any with a password, `?` or `#` in them. For another service, such as GitLab,
give the address where it serves the files as they are, not that of its web page.

Private repositories are not supported. Clone one yourself and install from the folder.

## Installing

| Command | What it installs |
|---|---|
| `igor -install discord_notify` | The first item of that name: the official source is looked in first, and then the others in the order they have in the config |
| `igor -install friends/discord_notify` | The one from that source |
| `igor -install libs/discord` | The library, if there is also a plugin of that name. `friends/libs/discord` works too |
| `igor -install discord_notify@1.2` | Only if the source has exactly that version |
| `igor -install ADDRESS` | From a repository that is not among your sources, once. If it has several plugins, add the name: `igor -install ADDRESS NAME` |
| `igor -install ADDRESS/plugins/NAME` | From the folder of one item, which needs no `index.json` |
| `igor -install ./folder` | From a folder on this computer: a repository, or the folder of one item |

A repository has one version of each item. For an earlier one, use the address with a tag
or commit, if its owner has one.

If a source cannot be reached, igor does not go on to the next. That could have something
else under the same name. Name the source to use it all the same.

The libraries that a plugin requires are installed with it, from the same repository. If
the workspace has one that is good enough, that is used.

### What you are shown

For each item: what it is and its version, where it comes from, with `THIRD-PARTY` if it is
not the official source, the libraries, [secrets](secrets.md) and
[commands](commands.md) it uses, whether you have those, and the files that would be
written. This is read from the code itself and not taken from what the repository says about
it. Without an `index.json` you also see the SHA-256 of each file, to compare with what
its owner published.

Answer `yes` to go ahead, `show` to read the README and all of the code first, and anything
else to change nothing.

Afterwards igor says what is left to do: what to add to `secrets.json`, with your own values,
and which commands to define. The first time the plugin uses a secret, igor
[asks you](secrets.md#what-protects-a-secret), as for any plugin.

### If something is there already

A plugin or library that is in the workspace is not written over, unless you add
`-replace`. You are then shown the differences before you decide.

There is an exception: a library that igor installed from the same source, and that nobody has
changed since, is brought up to date if a plugin you install needs that. The question says so.

A workspace has [one version of each library](libraries.md#requirements). If a plugin needs
another major version than one you have, it is refused, and the error names the plugins that
would stop working.

### Without asking

If there is no terminal, for example in a script, igor refuses. `-yes` goes ahead without a
question, but only for the official source and for folders on this computer. A third-party
repository on the web can hold something else tomorrow, and nobody would have looked at
it. In a script, clone the repository at a commit you have read, and install from the folder.

## What you have installed

```bash
bin/igor -installed
```

This lists each item with its version, where it came from and when, and says if a file has
been edited or removed since, by you or by the model. The record is `sources/installed.json`
in igor's home folder, which plugins and the model cannot reach.

## Updating

Nothing is ever updated by itself, and igor does not look for updates unless you ask:

```bash
bin/igor -update
```

This lists what is newer at its source. To see the differences and decide:

```bash
bin/igor -update discord_notify
```

If you have changed the plugin yourself, igor warns you that those changes would be lost.
A plugin that uses a secret needs your approval again, because its code has changed, and so
does each plugin that uses a library you update. A schedule that runs one of them is
[paused](schedule-changes.md) until you approve it. The question names those plugins and
schedules.

## Removing

```bash
bin/igor -uninstall discord_notify
```

igor removes only what it installed. It warns you if a schedule still uses the plugin, and
refuses to remove a library that something else needs. Libraries that nothing needs any more
stay, unless you add `-with-libraries`.

## In a chat

The model can search your sources and propose something to install. You are asked the same
question as on the command line. It can only name something in a source from the config. It
cannot add a source, use an address or a folder, or replace anything, and with nobody to
ask, as with `-p` or in the background, nothing is installed.

It has these tools only once igor has read the list of a source and found something in it.
igor does not do that on its own when it starts, so run `bin/igor -sources` once, also after
you have added a source by hand. Without that, or with empty sources, the model is told
nothing about this and it costs nothing. With it, each request is about 210 tokens longer. A
list is used for an hour before it is fetched again for a search. An install always fetches
it.

## What protects you, and what does not

- **An installed plugin is still code.** igor does not check that it is any good, or
  harmless. That is as true of the official source as of any other.
- **[The sandbox](sandbox.md)** limits it as it does every plugin. But it can read, change
  and delete anything in your workspace, and send it anywhere, unless you set
  `http.allow_hosts`.
- **Your approval** is needed before it uses a secret, unless you turned that off with
  `"secret_use"` in `tasks.auto_approve`. The question then says so.
- **Fingerprints** show that the files are the ones that the repository lists. They
  do not show that the list is honest: whoever can change the files there can change the
  list too. A third-party source is only as trustworthy as its owner, and as the safety of
  that person's account.
- **To read what a plugin is,** igor runs its `manifest()` before you are asked. It does so in an
  empty folder, with no network, secrets or commands, and for a few seconds at most.
- **Fetching** uses `https` only, also after a redirect, and sends nothing about you but the
  name `igor`. Private addresses are refused unless `http.allow_private` is on. A file may be
  as large as `limits.max_file_bytes`, one install may fetch 16 MB, and all of it may take two
  minutes. `http.allow_hosts` is about plugins and does not count here. A proxy is not used.

All files of an install are written, or none: if one fails, the others are put back. Only if
igor is killed at that very moment can a library be there without the plugin it was for.
Installing it again puts that right, if need be with `-replace`.
