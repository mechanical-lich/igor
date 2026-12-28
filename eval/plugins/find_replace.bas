function manifest()
    return {
        "name": "find_replace",
        "description": "Replace every occurrence of some text in a file.",
        "params": [
            {"name": "path", "type": "string", "description": "File to change", "required": true},
            {"name": "needle", "type": "string", "description": "Text to look for", "required": true},
            {"name": "replacement", "type": "string", "description": "Text to put in its place", "required": true},
            {"name": "output", "type": "string", "description": "File to write instead of changing the original"}
        ]
    }
endfunction

function run(args)
    let text = file_read(args["path"])
    let found = len(split(text, args["needle"])) - 1
    let target = get(args, "output", args["path"])
    file_write(target, replace(text, args["needle"], args["replacement"]))
    return "replaced " + found + " in " + target
endfunction
