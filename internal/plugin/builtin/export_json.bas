function manifest()
    return {
        "name": "export_json",
        "description": "Write data to a JSON file in the workspace. Object keys are written in alphabetical order.",
        "params": [
            {"name": "path", "type": "string", "description": "Path of the JSON file to write", "required": true},
            {"name": "data", "type": ["array", "object"], "description": "The data to write", "required": true},
            {"name": "compact", "type": "boolean", "description": "Write everything on one line instead of indenting it"}
        ]
    }
endfunction

function run(args)
    let data = args["data"]
    ' Models sometimes send the data as JSON text instead of real data.
    if typeof(data) = "string" then
        data = json_parse(data)
    endif
    file_write(args["path"], json_stringify(data, not get(args, "compact", false)) + "\n")
    return "wrote " + args["path"]
endfunction
