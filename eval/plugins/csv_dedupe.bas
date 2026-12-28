function manifest()
    return {
        "name": "csv_dedupe",
        "description": "Remove rows that repeat the value of a key column.",
        "params": [
            {"name": "path", "type": "string", "description": "CSV file in the workspace", "required": true},
            {"name": "key_column", "type": "string", "description": "Column that must be unique", "required": true},
            {"name": "output", "type": "string", "description": "CSV file to write", "required": true}
        ]
    }
endfunction

function run(args)
    let seen = {}
    let kept = []
    let rows = csv_parse(file_read(args["path"]))
    for each row in rows
        let key = row[args["key_column"]]
        if has(seen, key) then continue
        seen[key] = true
        kept = push(kept, row)
    next
    file_write(args["output"], csv_stringify(kept))
    return "kept " + len(kept) + " of " + len(rows) + " rows"
endfunction
