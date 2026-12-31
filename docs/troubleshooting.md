---
title: Troubleshooting
nav_order: 10
description: Common problems, session logs and known limits.
---

# Troubleshooting

## Common problems

| What you see | Likely cause | What to do |
|---|---|---|
| An error about the model as soon as you send a message | `base_url` or `name` in `igor.json` is wrong, or the server is not running | Check both; with Ollama, `ollama list` shows the exact model names |
| igor answers but never uses a tool | The model does not support tool calling | Choose one that does |
| Answers are wrong or igor goes round in circles | The model is too small for the job | Try a larger model |
| A long pause with "waiting for the model" | The model is writing a plugin, or reading a long conversation | Wait; Esc stops the turn if you would rather not |
| "No such file" for a file you can see | The file is outside the workspace | Put it under `igor-home/workspace/` |
| A schedule never runs | `igor-server` is not running, or the schedule is paused | Start the server; the Schedules view says why a schedule is paused |
| A scheduled script is late, and `bin/igor -tasks` says "held back" | A background prompt is changing that script | Wait for it to end. If the script is then different, the schedule is paused until you approve it |
| A schedule is paused because its script changed | A chat, a background prompt or you edited the script | Select it in the Schedules view: Enter shows what changed, and `r` lets you approve that or put the old version back |
| A schedule is paused because a command "is not defined in the config as it was" | You changed the command, or `igor-server` is still running with the config from before | Restart `igor-server`, then resume the schedule |
| igor refuses to start, naming a setting | A setting in `igor.json` is misspelt or not allowed with your `api` | The message says which one |

When igor does something you did not expect, look in its session log.

## Session logs

Each run writes a file such as `logs/session-20261223-210937.jsonl`, with one
JSON object per line. On the screen, each chat you open gets its own from the
first message you send in it. Every entry has a `time` and an `event`:

| Event | Contents |
|---|---|
| `session` | Model, endpoint, workspace and chat id for the run |
| `user` | Your message |
| `assistant` | The model's reply and any tool calls, with full arguments, plus the server's token counts for the request when it reports them |
| `tool_result` | The result exactly as the model saw it, and whether the tool failed |
| `retry` | The model server failed or refused because of a rate limit, and the request is to be sent again; with the reason and how long igor waits first |
| `trim` | The conversation was shortened to fit the context window, with sizes before and after |
| `error` | A failed or cancelled turn |

Because tool arguments are stored in full, every version of a plugin the
model writes can be recovered from the log, including ones it later
overwrote. The files are readable only by your user account.

## Known limits

- With Ollama and some other servers, igor cannot show which plugin is being written until the model has finished writing it. See [The screen](screen.md).
- The line-by-line chat and `-p` print the answer when it is complete, not as it is written.
- Finding a chat searches titles, not what was said in it.
- Notes are only written when you ask. igor does not decide for itself what is worth remembering.
- Trimming summarises removed turns mechanically, from your message and igor's final answer; it does not ask the model to write a summary.
- Plugin logs can be read only with `-plugin-log`, not on the screen.

[Background work](background-work.md#limits) has limits of its own.
