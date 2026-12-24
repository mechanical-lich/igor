function manifest()
    return {
        "name": "read_file",
        "description": "Read a text file from the workspace and return its contents.",
        "params": [
            {"name": "path", "type": "string", "description": "File path relative to the workspace root", "required": true}
        ]
    }
endfunction

function run(args)
    return file_read(args["path"])
endfunction
