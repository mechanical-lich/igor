# igor

igor is a small agent harness for your terminal. It connects a chat model to a set of
tools, and every tool is a plugin written in
[Mechanical Basic](https://github.com/mechanical-lich/mechanical-basic). Plugins can only
touch one folder on disk, the workspace, and the model can write new plugins for itself
while it works.

**[Read the documentation](https://mechanical-lich.github.io/igor/)**, or browse it in
[docs/](docs/index.md).

## Quick start

You need Go 1.26 or newer and a chat model that supports tool calling, on
[Ollama](https://ollama.com) or any other OpenAI-compatible server, such as LM Studio or a
hosted provider.

```bash
make build
cp igor.example.json igor.json
```

Set `base_url` and `name` in the `model` section of `igor.json`, then start igor:

```bash
bin/igor
```

[Getting started](docs/getting-started.md) goes on from here: a first conversation, notes,
and work that runs by itself. To work on igor itself, see
[Working on igor](docs/development.md).
