function manifest()
    return {
        "name": "wrap_text",
        "description": "Break long text into lines of a given width.",
        "params": [
            {"name": "text", "type": "string", "description": "Text to wrap", "required": true},
            {"name": "width", "type": "integer", "description": "Longest line in characters; default 72"}
        ]
    }
endfunction

function run(args)
    let width = get(args, "width", 72)
    let wrapped = ""
    let line = ""
    for each word in split(args["text"], " ")
        if line <> "" and len(line) + 1 + len(word) > width then
            wrapped += line + "\n"
            line = word
        elseif line = "" then
            line = word
        else
            line += " " + word
        endif
    next
    return wrapped + line
endfunction
