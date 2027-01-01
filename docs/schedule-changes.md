---
title: Failures and changed plugins
parent: Background work
nav_order: 4
description: Paused schedules, resuming, and approving a changed plugin.
---

# Failures and changed plugins

## When something goes wrong

- A failed run is recorded with its error and is not retried. The schedule
  carries on, and is paused after `tasks.max_failures` failures in a row.
- A schedule is paused if its plugin, or a script the plugin imports, is edited
  or deleted after you approved it. The changed code does not run, not even the
  part outside its functions: for a plugin task the server loads only the approved
  version, and no other plugin.
- It is paused as well if a [command](commands.md) that the plugin uses is changed in the
  config, or is gone. Resuming it shows what is different.
- A run is held back while a prompt task is changing its plugin; see
  [Plugins that are being changed](#plugins-that-are-being-changed).
- A task that was running when the server crashed or was killed is marked as
  failed at the next start. It is not run again, because it may have done part
  of its work. A summary is the exception, as it does nothing but ask the model.
- A prompt task or summary is stopped after `tasks.prompt_timeout_seconds`, two hours by
  default, in case the model server has hung.

The plugins of [threads](threads.md#approval) are held to the version you approved in the same
way.

## Plugins that are being changed

A prompt task may write a plugin, try it and
rewrite it several times. From the first time it writes or deletes a script until
it ends, however it ends, the server does not start any run of that plugin, nor of
a plugin that imports a script from `plugins/lib` being changed. A run that comes
due waits, and other plugins go ahead of it. If the plugin is missing at that
moment, it waits as well. Once the prompt task has ended:

- If the plugin is as you approved it, the run starts, late.
- If not, the schedule is paused until you approve the new version. A single run
  fails.

While it waits, the run is shown as held back, with the task it waits for, in
`-tasks`, the Tasks view, the inbox and the server's output. Afterwards the inbox
and `-task` say how late it was and why.

The server cannot see what a chat is changing. There, only the rule about approved
versions applies: if a run comes due when a chat has changed its plugin, nothing
unapproved runs, but the schedule is paused at once, even if the chat is about to
put the plugin back or ask you to approve it. Resume it when the chat is done. A
single run fails, and has to be set up again.

## Resuming

Once the cause is fixed, press `r` in the Schedules view, ask igor
to resume the schedule, or use `bin/igor -unpause <id>`. If the plugin is not the
version you approved, you are shown what changed and asked what to do; see
[When a plugin has changed](#when-a-plugin-has-changed).
A prompt cannot change, so it resumes without asking. The failure count starts afresh, and the next run is
at the schedule's next usual time; missed runs are not made up. Resuming also
accepts an edited plugin before the server has paused its schedule. To change a
schedule's prompt, arguments, summary or timing, cancel it and make a new one.

## When a plugin has changed

igor keeps a copy of the code you approve, the
plugin and every script it imports, so it can show you the difference:

```
What is different from the version you approved:
  plugins/sales_report.bas: changed, 1 line added and 1 removed
    by task t-20261224-101500-3fa2 (Tidy the reports), which ended on Thu 2026-12-24 10:21

plugins/sales_report.bas
  (line 7)
        total = total + val(row["amount"])
    next
  -     file_append("reports/sales.txt", "total " + str(total))
  +     file_write("reports/sales.txt", "total " + str(total))
    return "total " + str(total)
```

To look without deciding, use `bin/igor -task <schedule id>`, or press Enter on the
schedule in the Schedules view. When you resume it, the same is part of the
question, cut off after 200 lines, and you have three answers:

- `yes` approves the new version.
- `restore` puts back the version you approved. igor names the files it will
  overwrite and asks once more, because what they hold now is lost. Other plugins
  that import a restored script get the old one too. It is refused while a
  background prompt is changing one of those files.
- Anything else leaves everything as it was.

Only you can give these answers. The model can ask for a schedule to be resumed,
but the question comes to you, and with `-p` the answer is always no. If
`tasks.confirm_schedules` is `false` nobody is asked, and resuming accepts the
plugin as it is. To have the server accept changes by itself, see [Accepting changes automatically](#accepting-changes-automatically).

A change is put down to a background prompt only if the file is still exactly as
that prompt left it. For any other change igor can only say when the file was last
changed, since it does not record what chats, plugins or people write.

A single run that failed because its plugin had changed shows the same difference
with `bin/igor -task <id>`. It cannot be resumed, as its moment has passed.

The copies are in `tasks/approved/` in the home folder, where plugins cannot reach
them. One is deleted when no schedule or task needs it any more. No copy is kept of
a plugin larger than 1 MB with its imports. A schedule approved before igor kept
copies gets one at its next run, if the plugin is still as approved; otherwise you
are shown the plugin as it is now, with nothing to compare it to.

## Accepting changes automatically

With `"auto_approve": ["plugin_changes"]`
under `tasks`, a schedule whose plugin was changed is not paused. The server
accepts the version it finds and runs it. A single run whose plugin was changed
goes ahead too, instead of failing.

This gives up a check. A background prompt or a chat can then change the code that a
schedule runs, and the new code runs unattended at the next slot without anyone
having read it. What it can reach is limited as for any plugin, to the workspace
folder and to what your network settings allow. `igor-server` says at start that the
setting is on.

What stays the same:

- A plugin that a background prompt is changing is not run until that prompt has
  ended. What it is then is what is accepted. A chat is not waited for, so a version
  it has not finished can be accepted and run.
- The schedule is still paused if the plugin was deleted, does not load, has another
  name, or needs an argument that the schedule does not give.
- The schedule is paused if the definition of a [command](commands.md) it uses was changed.
  A new version of the plugin may use others of your commands, except those with
  `confirm`.
- Creating a schedule asks you, unless `tasks.confirm_schedules` is `false`.
- Schedules that were already paused stay paused until you resume them.
- Only the config file turns it on. It cannot be used with a config file inside the
  workspace, where a plugin could change it.

You can always see what was accepted. The inbox tells you, with who changed the
plugin where that is known, and the schedule says so in `-tasks` and the Schedules
view until you deal with it. `bin/igor -task <id>` shows the differences. To approve
the new version yourself, or `restore` the one you approved before, press `r` in the
Schedules view or use `bin/igor -unpause <id>`, although the schedule is not paused.

igor keeps one earlier version: the last one you approved yourself, however many
were accepted since. Versions in between are not kept, and the differences shown are
always from yours to the latest.
