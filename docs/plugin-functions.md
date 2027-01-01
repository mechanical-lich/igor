---
title: Functions for plugins
parent: Plugins
nav_order: 1
description: Files, HTTP, commands, dates, CSV and images from a plugin.
---

# Functions for plugins

| Function | Result |
|---|---|
| `file_read(path)` | File contents |
| `file_write(path, text)` | Replaces the file, creating folders as needed |
| `file_append(path, text)` | Adds to the end of the file |
| `file_exists(path)` | `true` or `false` |
| `file_list(path)` | Array of names; folders end in `/` |
| `file_delete(path)` | Removes one file or one empty folder |
| `dir_create(path)` | Creates a folder and any missing parents |
| `http_get(url)` | Response body; fails unless the status is 2xx |
| `http_request(method, url, body, headers, secret)` | `{"status", "body", "headers"}`; `body`, `headers` and `secret` are optional. `secret` is the name of one that igor adds to the address, or that is the whole address if `url` is empty; see [Secrets](secrets.md) |
| `secret(name)` | The value of a secret; see [Secrets](secrets.md) |
| `command(name [, params])` | What one of your commands writes, as text; fails if the command does. `params` is a map. `name` has to be written out in quotes; see [Commands](commands.md) |
| `notify(text)` | Sends you a message while the plugin is still running, and returns `true` or `false`; see [Notifications](notifications.md#messages-during-a-long-job) |
| `emit(event)` | In the plugin of a [thread](threads.md), tells igor that something has happened. `event` is a text, or a map with `text` and perhaps `id` and `data`, and for a [message](answering-messages.md#what-an-event-needs) more. Returns `{"accepted", "reason"}`. In any other plugin nothing comes of it; see [Threads](threads.md#emitevent) |
| `wait(seconds)` | Pauses for up to 3,600 seconds, or a fraction of one. Only in a plugin that runs [without end](threads.md#waitseconds); an error in any other |
| `stop_thread(reason)` | Ends the thread whose plugin calls it, and igor does not start it again until you do; see [Threads](threads.md#stop_threadreason). An error in any other plugin |
| `ws_open(address [, headers])` | Opens a websocket connection to a `wss://` address and returns its number. This and the next three work only in the plugin of a [thread](threads.md#staying-connected-to-a-service); they are an error in any other |
| `ws_read(connection, seconds)` | Waits for the next message, up to 3,600 seconds. Returns `{"text", "timed_out", "closed", "code", "reason"}` |
| `ws_send(connection, text)` | Sends a text, and returns `true`, or `false` if the connection is not open any more |
| `ws_close(connection [, code])` | Closes the connection, with the code 1000 if you give none |
| `log_write(text)` | Adds a line with the time to the plugin's own log, for you to read with `bin/igor -plugin-log <plugin>`. The model does not see it. The oldest lines go when the file is over 512 KB |
| `csv_parse(text [, delimiter])` | Array with one map per data row, keyed by the header names; all values are strings |
| `now()`, `now("utc")` | The current moment as text, such as `2026-12-24T19:36:03-05:00` |
| `today()` | The local date, such as `2026-12-24` |
| `timestamp()`, `timestamp(when)` | Seconds since 1970, now or for a given moment |
| `timestamp_exact()` | Seconds since 1970 now, with fractions, such as for working out how long something took. `str()` shows it in a short form that is hard to read |
| `date_format(when, pattern)` | A moment as text. The pattern uses `YYYY MM DD HH mm ss`, plus `YY`, `MMM`, `MMMM`, `ddd`, `dddd`; text in `[brackets]` is copied as it is |
| `date_add(when, amount, unit)` | The moment that many units later, or earlier if negative. Months and years follow the calendar: a month after 31 January is the last day of February |
| `date_diff(from, to, unit)` | Whole units between two moments, negative if `to` is earlier |
| `date_part(when, part)` | One field as a number: `year`, `month`, `day`, `hour`, `minute`, `second` or `weekday` (Monday is 1, Sunday is 7) |
| `csv_stringify(rows [, columns])` | CSV text from an array of maps, or of arrays; `columns` sets which columns and their order |
| `mermaid_to_svg(text [, theme])` | SVG text; the theme is `default`, `dark`, `neutral`, `forest` or `base` |
| `svg_to_png(svg [, scale])` | `{"data", "width", "height", "skipped"}`; pass `data` to `file_write` |

The name of a secret or a command has to be written out in quotes. The one exception is in
a [library](libraries.md#passing-the-name-of-a-secret), for an argument that its manifest
marks as the name of a secret.

A [library](libraries.md) can add functions of its own, which a plugin loads with `import`.

Wherever a date is expected, a function accepts a date (`2026-12-24`), a date
and time with or without a zone (`2026-12-24T19:36:03Z`, `2026-12-24 19:36`), or
seconds since 1970. A time without a zone is read as local time. Units are
`seconds`, `minutes`, `hours`, `days`, `weeks`, `months` and `years`.

Plus everything in Mechanical Basic's own library: strings, maps, arrays, JSON
and math. See its
[extended language reference](https://github.com/mechanical-lich/mechanical-basic/blob/main/docs/extended-language.md).
