function manifest()
    return {
        "name": "list_files",
        "description": "List the files and folders in a workspace folder. Folder names end with a slash.",
        "params": [
            {"name": "path", "type": "string", "description": "Folder path relative to the workspace root. Defaults to the root."}
        ]
    }
endfunction

function run(args)
    let names = file_list(get(args, "path", "."))
    if len(names) = 0 then
        return "(empty)"
    endif
    return join(names, "\n")
endfunction
