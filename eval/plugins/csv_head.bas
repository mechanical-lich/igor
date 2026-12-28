function manifest()
    return {
        "name": "csv_head",
        "description": "Show the first rows of a CSV file.",
        "params": [
            {"name": "path", "type": "string", "description": "CSV file in the workspace", "required": true},
            {"name": "count", "type": "integer", "description": "Rows to show; default 5"}
        ]
    }
endfunction

function run(args)
    let rows = csv_parse(file_read(args["path"]))
    return slice(rows, 0, min(get(args, "count", 5), len(rows)))
endfunction
