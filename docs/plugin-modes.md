---
title: How the model sees plugins
parent: Plugins
nav_order: 3
description: Full mode and index mode.
---

# How the model sees plugins

Model servers cache the prompt they have already read, and the tool list sits at
its start. Changing the list discards that cache, and the whole conversation is
read again: tens of seconds on a local model. `plugin_mode` offers two ways of
dealing with that.

## Full mode

`"full"` is the default. Every plugin is in the model's tool list with all its
parameters described. The list is held fixed during a turn: a plugin written in
that turn is called through the built-in `run_plugin` tool, with its name and
arguments, and joins the list on the next turn. Each plugin adds to every
request, and the turn after one is written or changed reads the conversation
again.

## Index mode

With `"index"`, the tool list holds only igor's own tools, so it never changes.
Workspace plugins are listed at the end of the instructions, one line each:

```
- csv_head(path, [count integer "Rows to show; default 5"]): "Show the first rows of a CSV file."
```

A line is meant to be enough to call the plugin. Arguments in brackets are
optional, and each is text unless a type follows its name. After that comes the
argument's description from the manifest, cut to about 70 characters and left out
if it adds nothing to the rest of the line, as for `path` here. The values an
argument accepts are known to the model only from that description, so a plugin
works best if it names them early: `"T1, T2 or T3"`. The descriptions in one line
are limited to 240 characters together, required arguments first. The plugin's
own description is cut to about 60. Line breaks and anything that could pass for
a heading or an instruction are taken out of all of them.

The model calls every plugin through `run_plugin`. If a line is not enough,
another tool, `describe_plugin`, gives all the details. For the 33 plugins in
`eval/plugins` a line is 153 characters on average and a full definition 359.

The list in the instructions is not rewritten each time a plugin changes, as
that would cost the same re-read. The model is kept up to date like this:

| What happens | How the model finds out |
|---|---|
| It writes, edits, renames or deletes a plugin | The result of that tool call says which plugins are ready, with their arguments, and which are gone |
| The conversation is trimmed, which can remove such a result | The list is rewritten. Most of the conversation has to be read again then anyway |
| Something else adds a plugin or changes its arguments: you, a background task, another chat, or a turn that failed or was stopped | The list is rewritten at the start of the next turn. This costs a re-read, but nothing else would tell the model |
| Something else deletes a plugin, or changes only what it does or says | The list stays until it is next rewritten. Calling a plugin that is gone gives an error naming the closest ones there are |
| You open a saved chat, or go to another and come back | The chat starts with the current list |

## Libraries

In both modes, the instructions have a line for each [library](libraries.md) with a
manifest, and there is a tool for the details, `describe_library`. The lines are kept up to
date in the way described for index mode. Without such a library, or for a model that may
not write plugins, there is neither.

## Missing arguments

In both modes a call that leaves out a required argument fails with the names of
what is missing and of what the plugin takes. In index mode the result also says
so if the model gave an argument the plugin does not have.
