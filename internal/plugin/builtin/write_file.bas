function manifest()
    return {
        "name": "write_file",
        "description": "Create or replace a text file in the workspace. Missing folders are created. Set append to true to add to the end instead of replacing.",
        "params": [
            {"name": "path", "type": "string", "description": "File path relative to the workspace root", "required": true},
            {"name": "content", "type": "string", "description": "The full text to write", "required": true},
            {"name": "append", "type": "boolean", "description": "Add to the end of the file instead of replacing it"}
        ]
    }
endfunction

function run(args)
    if get(args, "append", false) then
        file_append(args["path"], args["content"])
    else
        file_write(args["path"], args["content"])
    endif
    return "wrote " + len(args["content"]) + " characters to " + args["path"]
endfunction
