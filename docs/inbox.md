---
title: The inbox
parent: Background work
nav_order: 3
description: How igor tells you what happened while you were away.
---

# The inbox

When you start igor, it says if there is news, and the Inbox view
shows what happened since you last looked. With `-plain` it is printed before the
chat begins. There is a line for each background task that finished, and one for
each schedule that ran, with how many runs failed and the last error. Below that
is the start of what its latest successful run produced: what the plugin
returned, or the model's answer. A run that had [nothing to report](summaries.md) leaves
the output before it in place. So "tell me X every morning" puts X in the
inbox. To read all of it, press Enter on the entry, or use `bin/igor -task` with
the id shown.

To be told at the time, have results sent to a service such as Discord or Slack; see
[Notifications](notifications.md). If one could not be sent, the inbox says so and why.

Schedules that are paused are listed every time until you resume or remove them.
So are [threads](threads.md) that wait for you to approve a plugin. Of the
[messages](answering-messages.md) that igor answers, only those that went wrong are in it.
You can also ask igor what happened while you were away.

`bin/igor -inbox` shows the same at any time. Neither it nor `-p` counts as
telling you, so it is all still news afterwards; only opening the Inbox view or
starting a chat with `-plain` moves the inbox on. Cancelled tasks and removed
schedules are left out.

Records you have not been told about are kept beyond `tasks.keep_finished`: up
to 500 background tasks, and the last 20 failed runs of each schedule, and as many whose notification could not be sent. Past that
the oldest are deleted unseen, so that a chat you never open cannot fill the
disk. Each schedule counts its own runs and failures, so those numbers are right
even when the records have gone. The record of its latest run is always kept, and
the schedule itself holds the first 2,000 characters of the latest output. For a
scheduled prompt the last 20 runs are kept, for later runs to look up, and for a plugin
with a summary the last 20 summaries.
