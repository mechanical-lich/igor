---
title: Built-in tools
parent: Plugins
nav_order: 2
description: The tools compiled into igor.
---

# Built-in tools

These are compiled into igor and cannot be replaced by a workspace plugin of
the same name:

| Tool | What it does |
|---|---|
| `read_file`, `write_file`, `list_files`, `delete_file` | Work with workspace files |
| `http_get` | Fetch a URL |
| `mermaid_to_svg` | Convert a Mermaid diagram, given as text or as a file, to an SVG file |
| `svg_to_png` | Convert an SVG file to a PNG file, optionally scaled |
| `query_csv` | Answer a question about a CSV file: filter rows, then list them, or count, sum, average, min or max them, per group if wanted |
| `export_csv` | Write rows of data to a CSV file |
| `export_json` | Write data to a JSON file |

If you have defined [commands](commands.md), the model has a tool for those as well,
`run_command`, which can be named in `disabled_tools` like the others.

`disabled_tools` turns a tool off everywhere. To have only some of them for one purpose, use a
[role](roles.md).

## Conversions

The conversions are done inside igor; no browser, Node or other program is
needed. Mermaid diagrams are drawn by
[go-mermaid](https://github.com/zkrebbekx/go-mermaid), an independent
implementation, so the layout differs from mermaid.js.

`svg_to_png` covers shapes, paths, text, gradients, arrowheads and simple CSS.
It does not support embedded images, filters, masks, clipping, patterns or
HTML inside an SVG, and it uses its own fonts, which have no Chinese, Japanese,
Korean or emoji characters. Anything left out is named in the tool's result.

## Exports

`export_csv` and `export_json` write keys in alphabetical order, because maps
do not keep the order they were written in. For CSV, pass `columns` to choose
the order.

## Querying CSV files

`query_csv` called with only a `path` shows the columns, five sample rows and
the number of rows. Otherwise it says how many rows matched, and marks a list
that `limit` has cut short (20 rows or groups by default). A sorted list always
includes the column it is sorted by, and comes with how its values were compared
and whether the limit fell in the middle of a tie. It compares and sorts by these
rules:

- Two numbers compare as numbers. Two ISO dates or timestamps compare as
  moments, where a day alone means its start; if either has no time zone, zones
  are ignored. Anything else compares as text, case included.
- Blank cells never match `<`, `<=`, `>` or `>=`, and sort last in either
  direction. Numbers sort before dates, and dates before other text.
- `sum` and `avg` skip blank cells and say how many. Any other cell that is not
  a number, such as `$5` or `1,200`, is an error. Results that are not whole
  are rounded to 6 decimal places.
- Dates such as `11/30/2026` are refused where order matters, rather than put
  in the wrong order.
