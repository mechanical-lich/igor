function manifest()
    return {
        "name": "read_file",
        "description": "Read a text file from the workspace. Long results are cut off, so for a large file pass offset and limit to read it in parts, or write a plugin that processes the whole file.",
        "params": [
            {"name": "path", "type": "string", "description": "File path relative to the workspace root", "required": true},
            {"name": "offset", "type": "integer", "description": "Number of characters to skip from the start. Defaults to 0."},
            {"name": "limit", "type": "integer", "description": "Maximum number of characters to return. Defaults to the rest of the file."}
        ]
    }
endfunction

function run(args)
    let text = file_read(args["path"])
    let offset = get(args, "offset", 0)
    if has(args, "limit") then
        return mid(text, offset + 1, args["limit"])
    endif
    if offset > 0 then
        return mid(text, offset + 1)
    endif
    return text
endfunction
