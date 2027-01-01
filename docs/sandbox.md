---
title: The sandbox
nav_order: 7
description: What plugins can and cannot reach.
---

# The sandbox

Plugins can be written by the model, so igor limits what any of them can reach.

## Files

Every path a plugin uses is resolved inside the workspace. `..`
cannot climb out, a leading `/` means the workspace root, and symlinks that
point outside the workspace are refused. Error messages do not reveal host
paths. A file is replaced in one step, so nothing that reads it at that moment,
in igor or outside it, gets a part of the new text. Until then the new text is in
a file beside it whose name begins with `.igor-saving-`; plugins cannot see or use
such names. Text is appended to the file itself.

## Network

Only `http` and `https` are allowed. By default, requests to
loopback, private-network, link-local and cloud-metadata addresses are
refused. The check is made on the address actually connected to, so it also
covers redirects and host names that resolve to a private address. Set
`allow_hosts` to restrict plugins to specific hosts.

### Websockets

The plugin of a thread can [stay connected](threads.md#staying-connected-to-a-service) to a
service. The same rules apply as for a request, and the same code checks them: `allow_hosts`, the
check of the address that is connected to, and no proxy. Besides:

- Only `wss` is allowed, which is encrypted. `ws` is for private addresses, with
  `http.allow_private`, and for no others.
- A redirect is not followed. All that is sent later is checked against the address that the
  plugin gave, so the connection has to be to that one.
- A plugin can set headers for opening the connection, apart from those that belong to the
  protocol itself.
- igor closes all connections of a plugin when that ends or is stopped.

## Commands

There is one deliberate way out of the workspace: a [command](commands.md), which is a
program with its arguments that you define in the config, and that plugins and the
model can run by name. It is narrow on purpose. Being able to run any program would
undo everything else on this page, so:

- Only the config file defines commands, and it cannot be inside the workspace then.
- There is no shell. A script gives a name and values for the parameters you declared,
  and each value has to be one that you said is accepted.
- The program gets none of igor's keys, and starts in an empty folder.
- One marked `confirm` runs only if you say yes, each time.

What the program itself does is not limited. Without a `commands` section there is no way
out.

## Runaway scripts

Each tool call is stopped at the timeout or the
iteration limit, whichever comes first. A script cannot catch either.

The one exception is the plugin of a [thread](threads.md), which only the config
can start. It has neither limit. It can also keep up to five connections open. It is stopped when you stop it or `igor-server`, and when
its code changes, and it cannot catch that either.

## What is not sandboxed

igor's own connection to the model is not subject
to the network rules. Nor is anything that a command does. What igor fetches when you
[install a plugin](installing.md) has rules of its own: `https` only, and no private
addresses unless `http.allow_private` is on.

## Keys and tokens

Do not put them in the workspace, where the model can read them.
See [Secrets](secrets.md).
