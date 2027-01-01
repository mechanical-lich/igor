---
title: Tuning a local model
parent: Configuration
nav_order: 2
description: The settings that change how fast igor feels.
---

# Tuning a local model

On a local server most of a turn is spent by the model reading and writing,
so these are the settings that change how fast igor feels:

| Setting | Effect |
|---|---|
| `limits.max_tool_output` | The largest lever measured so far. Every character of tool output is read by the model, and re-read whenever the server's cache is lost. Lowering this from 20,000 to 6,000 roughly halved run times in testing. Too low and the model sees too little of a file to work with. |
| `model.reasoning_effort` | `"none"` turns the model's thinking off, and `"low"` shortens it if the model has levels. Many models only have on and off, and then `"low"` is the same as on; on Ollama, igor warns about that. See [Thinking levels](model-profiles.md#thinking-levels). In testing on simple tasks, turning thinking off saved a few seconds per step without costing accuracy; harder tasks may need it. |
| `model.api`, `model.draft_num_predict`, `model.num_batch` and `model.keep_alive` | With `"api": "ollama"`, igor talks to Ollama's own endpoint, which accepts runtime options the OpenAI-compatible one silently ignores. `draft_num_predict` and `num_batch` are two of them, and their best values depend on the hardware. `keep_alive` avoids waiting for the model to load again after a break. |
| `plugin_mode` | `"index"` keeps the prompt small when there are many plugins, and saves reading the conversation again after one is written. How reliably your model works with it has to be measured; see [Measuring reliability](evaluating.md). |
| `model.temperature` | Does not change speed, but a lower value makes the model's plugins more consistent from run to run, which means fewer retries. |
| `model.context_tokens` | With `"api": "ollama"` this sets the size, and a larger one takes more memory. Otherwise keep it equal to the server's. It decides when igor trims the conversation, and each trim makes the server re-read what is left. |

Measure rather than guess: `igor-eval` runs the same tasks under any config
file and reports average time per run, so two configs can be compared
directly. See [Measuring reliability](evaluating.md). Results are only comparable when nothing
else is using the model server at the same time.
