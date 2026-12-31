# Getting started with igor

This guide takes you from a fresh checkout to a working assistant in about
fifteen minutes: build igor, point it at a model, ask it about a file, have it
remember something, and set up a job that runs by itself.

The [README](README.md) is the reference for everything here. This guide only
covers the path through it that you need first.

## What you need

- **Go 1.26 or newer**, to build igor.
- **A chat model that supports tool calling.** The simplest choice is
  [Ollama](https://ollama.com) running on your own machine or network. Any
  OpenAI-compatible server also works, as does a hosted service such as
  OpenRouter.
- **A terminal.** The full-screen interface needs at least 40 columns by 12
  rows, and shows its list of views from 72 columns up.

igor leans heavily on the model. It has to choose tools, pass them the right
arguments, and sometimes write small programs. Larger models do this much more
reliably than small ones.

## 1. Build it

From the root of this repository:

```bash
make build
```

This puts the programs in the `bin/` folder. Without Make, `go build -o bin/ ./cmd/...`
does the same.

`igor` is the assistant you talk to. `igor-server` is a second program that
runs scheduled and background work; you only need it from step 7 onwards.

## 2. Point it at your model

Copy the example configuration:

```bash
cp igor.example.json igor.json
```

Open `igor.json` and set two things in the `model` section:

- `base_url`: where your model server is. For Ollama on the same machine that
  is `http://localhost:11434/v1`.
- `name`: the model to use, exactly as your server names it. With Ollama,
  `ollama list` shows what you have.

Everything else can stay as it is. In fact the whole file can be as short as
this, because any setting you leave out takes its default:

```json
{
  "model": {
    "base_url": "http://localhost:11434/v1",
    "name": "qwen4:latest"
  }
}
```

`igor.json` is ignored by git, so your settings stay local.

**More than one model?** Give each a profile, and press Ctrl-P in a chat to
switch. See "Model profiles" in the README.

**Using a hosted service?** Set `base_url` to the service's address and
`api_key_env` to the *name* of the environment variable that holds your key,
then export that variable in your shell. The key itself never goes in the
file. Read "Using OpenRouter" in the README first: with a hosted model your
conversation and file contents leave your machine, and you pay per request.

## 3. Check it starts

```bash
bin/igor -tools
```

This lists the tools igor will offer the model, and does not contact the
model. You should see the built-in ones: `read_file`, `write_file`,
`list_files`, `delete_file`, `http_get`, `query_csv`, `export_csv`,
`export_json`, `mermaid_to_svg` and `svg_to_png`.

Running it also creates igor's home folder, `igor-home`, next to the config
file. Everything igor makes lives there:

| In `igor-home` | What it holds |
|---|---|
| `workspace/` | The only folder igor's tools can read and write |
| `chats/` | Your saved conversations |
| `notes.md` | What you have asked igor to remember |
| `tasks/` | Schedules and background tasks |
| `logs/` | A full record of every session |

That first row is the important one. igor's tools cannot see or change
anything outside `workspace/`, whatever the model asks for.

## 4. Have a first conversation

Give igor something to work with. This repository includes a file of 500
made-up users; copy it into the workspace:

```bash
mkdir -p igor-home/workspace/data && cp eval/fixtures/data/users.csv igor-home/workspace/data/
```

Now start igor:

```bash
bin/igor
```

It opens on a new chat, using the whole terminal. Type a question and press
Enter:

```
In data/users.csv, how many users are on the "team" plan?
```

You will see each step as igor takes it, then the answer, which should be 50.
Try a second one:

```
Which country has the most users, and how many?
```

That should be the US, with 189.

A few keys are worth knowing straight away. F1 lists the rest.

| Key | What it does |
|---|---|
| Enter | Send your message |
| Esc | Stop the current turn |
| Tab | Move to the next view: Chats, Tasks, Schedules, Inbox, Notes |
| Ctrl-N | Start a new chat |
| Ctrl-O | Pick a step to see exactly what a tool was given and what it returned |
| Ctrl-D | Quit, when nothing is typed |

If the screen does not suit your terminal, `bin/igor -plain` gives a simple
line-by-line chat, and `bin/igor -p "your question"` answers one question and
exits.

## 5. Let it build a tool

igor's tools are small programs called plugins, written in a dialect of BASIC.
When igor needs something it has no tool for, it writes a plugin for itself.
Ask for something the built-in tools cannot do:

```
Create a tool that counts the words in a text file, then write a short
paragraph about lighthouses to notes/lighthouse.txt and count its words.
```

Watch the steps: igor writes `plugins/word_count.bas` (or a similar name),
runs it once to check it works, and uses it. If its first attempt has a
mistake, the error goes back to the model and it fixes the plugin, which you
will see as a "Fixing plugin" step.

The plugin is now a permanent tool. It is an ordinary file in
`igor-home/workspace/plugins/`, so you can read it, edit it or delete it. Run
`bin/igor -tools` again and it is in the list.

## 6. Notes and past chats

**Chats are saved automatically**, after every turn. Quit igor, then come back
to where you were:

```bash
bin/igor -resume
```

Inside igor, the Chats view (press Tab) lists every saved chat. Type to filter
by title, press Enter to open one, and Ctrl-X to delete one.

**Notes are how igor remembers things between chats.** Each chat starts fresh,
except for what you have told igor to keep:

```
Remember that my reports go in the reports folder, named by date.
```

Start a new chat with Ctrl-N and ask where your reports go; it knows. igor
saves a note only when you ask it to, never on its own judgement. The Notes
view shows them all, and you can also edit `igor-home/notes.md` by hand. To
remove one, ask igor to forget it.

## 7. Work that runs by itself

For anything that should happen later, or repeatedly, start the server in a
second terminal and leave it running:

```bash
bin/igor-server
```

Then ask igor, in a chat, for what you want. Three examples, each a different
kind of job:

```
In 2 minutes, put "Hello from igor" in my inbox.
```

```
Every weekday at 8am, save a report of how many users are on each plan in
data/users.csv to the reports folder, with the date in the file name.
```

```
Write me a new haiku every hour, starting now.
```

Before igor creates any of these it stops and asks you to approve it, showing
exactly what will run and when. Type `yes` and press Enter. It asks because
the job carries on after you close the chat.

The three examples work differently, and igor picks the right one:

- **A one-off** runs once at the time you gave, then is finished.
- **A scheduled plugin** is a script igor writes and tests first. Each run
  just executes the script; the model is not involved, so it is fast and does
  the same thing every time. This is the right form for reports.
- **A scheduled prompt** asks the model afresh on every run. Use it when each
  run needs new writing or judgement, as a haiku does.

**Seeing what happened.** Results arrive in the inbox. igor shows you what is
new when you next start a chat, and the Inbox view has it at any time, with
the latest output of each schedule. The Schedules and Tasks views show what is
set to run and what has run. From the command line:

```bash
bin/igor -inbox
```

```bash
bin/igor -tasks
```

To stop something, select it in the Schedules or Tasks view and press `x`, or
ask igor to cancel it.

If `igor-server` is not running, nothing is lost: jobs wait, and anything that
came due runs once when the server next starts.

## When something goes wrong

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
| igor refuses to start, naming a setting | A setting in `igor.json` is misspelt or not allowed with your `api` | The message says which one |

Every session is recorded in full in `igor-home/logs/`, including each tool
call and its result. When igor does something you did not expect, that is
where to look.

## Where to go next

All in the [README](README.md):

- **Configuration** lists every setting. "Tuning a local model" covers the
  ones that affect speed.
- **The sandbox** explains exactly what plugins can and cannot reach, on disk
  and over the network.
- **Plugins** describes the plugin format and the functions available, if you
  want to write or edit one yourself.
- **Background tasks and schedules** covers timing rules, what happens when a
  run fails, and pausing and resuming.
- **Measuring reliability** describes `igor-eval`, which runs a set of tasks
  repeatedly so you can compare models or settings with numbers.
