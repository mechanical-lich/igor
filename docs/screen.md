---
title: The screen
parent: Using igor
nav_order: 2
description: The views and keys of the full-screen interface.
---

# The screen

`bin/igor` opens a full-screen interface: a list of views on the left, the chosen one on the right, and at the bottom a
line of keys and a status line. The status line shows the model, about how full
its context window is, and whether `igor-server` is running. Tab and Shift-Tab
move between the views:

## Views

| View | What it is for |
|---|---|
| Chat | Talk to igor. Steps appear as they happen, one line each, and the answer as it is written. |
| Chats | Your saved chats, most recently used first. Type to find one by its title. Open or delete one, or start another with New chat at the top. |
| Tasks | The [threads](threads.md) in your config, if there are any, and how they are doing. Below them background tasks, newest first, with their status. Open one for its result or error and the path of its log. |
| Schedules | What is set to run, repeatedly or once. When each one runs in words, its next run, how it has gone so far, and why it is paused if it is. The chosen one also shows the start of its latest output. |
| Inbox | What has happened since you were last told, with the latest output of each schedule. Enter opens the run or task for all of it. Opening the view counts as telling you. |
| Notes | What you have asked igor to remember. |

The numbers beside the views are how many entries each has. For Tasks, `1 of 5`
means one of five has not finished. For the Inbox it is how much is new. The
views read igor's files again every second, so work done by `igor-server` shows
up by itself.

## Keys

| Key | What it does |
|---|---|
| Tab, Shift-Tab | Next or previous view |
| F1, or `?` when nothing is typed | List the keys |
| Esc | Back. In the Chat view, stop the current turn |
| Ctrl-N | New chat, from any view |
| Ctrl-P | Choose the model profile this chat uses |
| Ctrl-G | Choose the [role](roles.md) this chat is in |
| Ctrl-C | Stop the current turn. When igor is idle, twice to quit |
| Ctrl-D | Quit, when nothing is typed. A turn in progress is stopped |
| Enter | Send the message, or open the chosen entry |
| Ctrl-J, Alt-Enter or Shift-Enter | New line in the message. Shift-Enter works only in some terminals |
| Up, Down | Earlier and later messages, or move in a list |
| Page Up, Page Down | Scroll |
| Ctrl-O | Choose a tool step with Up and Down; Enter opens it to show the tool's name, its arguments and its result in full, `a` opens all |
| Ctrl-R | Show or hide the model's thinking |
| `x` or Ctrl-X | Delete a note, cancel a task, remove a schedule or stop a thread, after asking. In Chats, Ctrl-X only |
| `r` | Resume a paused schedule, or start a thread and approve its plugin |
| `p` | In Tasks and Schedules: choose the model profile a prompt runs on |

## While igor works

While igor works, the line above the input box says which step it is on, what it
is doing and how long the whole turn has taken so far, for example `step 3,
writing plugin haiku_writer, 41s. Esc stops it.` A step is one request to the
model and the tools it asks for. igor can be waiting for the model, thinking,
answering, preparing the next action or running a tool.

Some servers, Ollama included, send nothing at all while the model is writing a
tool call, and then the whole call at once. When a plugin is being written that
can take many seconds. igor cannot know which tool or plugin it will be, so after
a pause in the middle of a reply it says `preparing the next action (probably
writing code)`, or `probably writing code` where there is less room. With a server that does send tool calls as they are written, it
gives the name as soon as that has arrived.

If the model does not say or think anything before the call, there is no reply to
go by. After 5 seconds without one, `waiting for the model` becomes `waiting for
the model (it may be writing code)`, or `waiting (may be writing code)` where
there is less room. The model may also still be reading the conversation; igor
cannot tell the two apart.

## Thinking

Thinking is hidden until you press Ctrl-R, or start igor with `-thinking`. Only
some models think, and not every server passes it on. It is there only to be
looked at: igor does not send it back to the model or save it, so it is gone when
you open the chat again.

## Stopping a turn

A stopped or failed turn is not remembered by igor, and the Up key brings the
message back so you can change it. Opening another chat while igor is working
asks first, because it stops the turn.

## Questions from igor

When igor wants to create a schedule, or run a plugin that uses a secret, a
question takes over the screen. Type `yes` and press Enter to approve it; anything
else refuses. If the question is too long for the window you have to scroll to its
end before a yes counts.

## Text and window size

Text from tools, files and the web is shown with its control characters replaced
by visible symbols such as `␛`, so that it cannot change the screen. Answers are
shown with their headings, lists, bold text and code set apart, and the rest as
the model wrote it.

It needs a window of at least 40 columns by 12 rows. Below 72 columns the list
of views is hidden, but the keys still work. It does not use the mouse.
