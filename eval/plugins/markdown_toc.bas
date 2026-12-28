function manifest()
    return {
        "name": "markdown_toc",
        "description": "Build a table of contents from the headings of a Markdown file.",
        "params": [
            {"name": "path", "type": "string", "description": "Markdown file", "required": true},
            {"name": "deepest", "type": "integer", "description": "Deepest heading level to include; default 3"}
        ]
    }
endfunction

function run(args)
    let toc = []
    for each line in split(file_read(args["path"]), "\n")
        let level = 0
        while level < len(line) and mid(line, level + 1, 1) = "#"
            level++
        wend
        if level = 0 or level > get(args, "deepest", 3) then continue
        let indent = ""
        for i = 2 to level
            indent += "  "
        next
        toc = push(toc, indent + "- " + trim(mid(line, level + 1)))
    next
    return join(toc, "\n")
endfunction
