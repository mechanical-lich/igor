---
title: Chats and notes
parent: Using igor
nav_order: 3
description: What igor keeps between conversations.
---

# Chats and notes

## Chats

Each conversation is saved to `chats/` in the home folder after
every completed turn, so quitting or a crash loses at most the turn in
progress. `bin/igor -chats` lists them, most recently used first, with an id,
the number of turns and how each one started. `bin/igor -resume` continues the
latest and `bin/igor -chat <id>` a particular one, and the Chats view does all of
this without leaving igor. A resumed chat uses igor's
current instructions, notes and list of plugins, not the ones it was saved with. It stays in
the [role](roles.md) it was in. A chat that
was trimmed to fit the model's memory is saved in its trimmed form; the
session logs still hold the full text.

Deleting a chat, in the Chats view or with `-delete-chat`, removes its file and
every session log that belongs to it, because the logs hold the same
conversation in full. It cannot be undone. Files igor made in the workspace, and
tasks and schedules set up in the chat, are left alone. If the chat is also open
in another igor, its next turn there saves it again.

## Notes

igor remembers nothing from one chat to the next except notes.
Ask it to remember something ("remember that reports go in the reports
folder") and it saves a one-line note; ask it to forget something and it
removes the matching note. Notes are loaded into the instructions of every
new session. igor is told to save a note only when you ask, never on its own
initiative, because a wrong note would mislead every later session.

Notes are kept in `notes.md` in the home folder, one per line, and you can
edit the file by hand. A single note is limited to 500 characters and the
file to 6,000, since all of it is read by the model at the start of every
session.

Chats and notes are outside the workspace, so plugins cannot read or change
them. The model can only change notes through its `remember` and `forget`
tools.
