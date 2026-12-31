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

## Runaway scripts

Each tool call is stopped at the timeout or the
iteration limit, whichever comes first. A script cannot catch either.

## What is not sandboxed

igor's own connection to the model is not subject
to the network rules.

## Keys and tokens

Do not put them in the workspace, where the model can read them.
See [Secrets](secrets.md).
