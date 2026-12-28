function manifest()
    return {
        "name": "csv_join",
        "description": "Join two CSV files on a column they share.",
        "params": [
            {"name": "left_path", "type": "string", "description": "First CSV file", "required": true},
            {"name": "right_path", "type": "string", "description": "Second CSV file", "required": true},
            {"name": "on", "type": "string", "description": "Column found in both", "required": true},
            {"name": "output", "type": "string", "description": "CSV file to write", "required": true}
        ]
    }
endfunction

function run(args)
    let shared = args["on"]
    let lookup = {}
    for each row in csv_parse(file_read(args["right_path"]))
        lookup[row[shared]] = row
    next
    let joined = []
    for each row in csv_parse(file_read(args["left_path"]))
        if not has(lookup, row[shared]) then continue
        let extra = lookup[row[shared]]
        for each name in keys(extra)
            row[name] = extra[name]
        next
        joined = push(joined, row)
    next
    file_write(args["output"], csv_stringify(joined))
    return "joined " + len(joined) + " rows"
endfunction
