---
title: Conversation memory
parent: Configuration
nav_order: 4
description: How igor keeps a long chat inside the context window.
---

# Conversation memory

A model can only read a fixed amount at once, its context window. When a
conversation outgrows it, a local server such as Ollama does not report an
error: it silently drops the oldest text, which is igor's instructions. To
prevent that, igor estimates the size of each request and trims the
conversation itself before it gets there, losing the least useful text first:

1. **Old tool output.** Results from earlier turns are cut to their first 200
   characters, and large arguments to old tool calls, such as the source of a
   plugin written several turns ago, are removed. The files themselves are
   untouched, and the model can run a tool again.
2. **Old turns.** The oldest exchanges are removed and replaced by a single
   note listing what you asked, which tools were used and what igor answered.
3. **Tool output in the current turn**, oldest first, always keeping the two
   most recent results.

The system prompt and the current turn's latest results are never trimmed.
Sizes come from the token counts the server reports, with an estimate for
text added since the last reply.

Trimming starts when three quarters of the space left after the system
prompt and tool list is in use, and continues until half is free. It works in
large steps because changing earlier messages makes the server re-read
everything after them. igor says so when it happens, and the session
log records it as a `trim` event.

With `"api": "ollama"`, igor asks Ollama to run the model with a window of
`model.context_tokens`. If the model is loaded with another size, Ollama loads it
again. With `"api": "openai"` igor cannot ask for a size, so set
`model.context_tokens` to match your server. Ollama shows the value in use under
`CONTEXT` in `ollama ps`. Too high, and the server drops text before
igor trims; too low, and igor forgets sooner than it needs to.
