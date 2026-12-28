function manifest()
    return {
        "name": "count_by_column",
        "description": "Count the rows of a CSV for each value of a column.",
        "params": [
            {"name": "path", "type": "string", "description": "CSV file in the workspace", "required": true},
            {"name": "column", "type": "string", "description": "Column to count by", "required": true}
        ]
    }
endfunction

function run(args)
    let counts = {}
    for each row in csv_parse(file_read(args["path"]))
        let value = row[args["column"]]
        counts[value] = get(counts, value, 0) + 1
    next
    return counts
endfunction
