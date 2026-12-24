function manifest()
    return {
        "name": "delete_file",
        "description": "Delete one file, or one empty folder, from the workspace.",
        "params": [
            {"name": "path", "type": "string", "description": "Path relative to the workspace root", "required": true}
        ]
    }
endfunction

function run(args)
    file_delete(args["path"])
    return "deleted " + args["path"]
endfunction
