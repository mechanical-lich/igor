---
title: Using OpenRouter
parent: Configuration
nav_order: 3
description: Run igor on a hosted model.
---

# Using OpenRouter

[OpenRouter](https://openrouter.ai) offers many hosted models behind one
OpenAI-compatible API. This section follows its documentation; igor has not been
tested against the live service.

Two things differ in kind from a server of your own:

- **Your data goes to a third party.** Every request sends igor's instructions,
  your notes, the conversation so far and the contents of any file a tool
  returned to OpenRouter, and on to the provider that runs the model.
- **You pay for every token.** That includes scheduled and background prompts,
  which run with nobody watching. igor has no spending cap, so set one with
  OpenRouter, for example a credit limit on the key.

```json
"model": {
  "api": "openai",
  "base_url": "https://openrouter.ai/api/v1",
  "name": "<provider>/<model>",
  "api_key_env": "OPENROUTER_API_KEY",
  "context_tokens": 131072,
  "extra_body": {
    "provider": {"data_collection": "deny"},
    "reasoning": {"effort": "low"}
  }
}
```

- `api_key_env` is the name of the environment variable that holds the key, not
  the key itself. Set it for `igor-server` too.
- Pick a model that supports tool calling; igor cannot work without it. Set
  `context_tokens` to that model's context window. As every token read is paid
  for, a lower value also limits what a long chat costs per request.
- Remove `draft_num_predict`, `num_batch` and `keep_alive` if you have set them.
  They are for Ollama only, and igor refuses them with `"api": "openai"`.
- `provider` controls where requests may go. `{"data_collection": "deny"}` leaves
  out providers that may keep your data, and `{"zdr": true}` allows only those
  that promise to retain none.
- `reasoning` is OpenRouter's own form of the thinking setting: an `effort` of
  `max`, `xhigh`, `high`, `medium`, `low`, `minimal` or `none`. Use it in place of
  `model.reasoning_effort`, which igor sends in OpenAI's form, not together with
  it.

If a server limits how often it may be asked, igor waits as long as the server
says, or some seconds if it does not say, and tries again, three attempts in all.
If the server asks for more than a minute, the turn ends with an error that says
how long. Running out of credit ends the turn at once.
