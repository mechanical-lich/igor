function manifest()
    return {
        "name": "csv_to_markdown",
        "description": "Turn a CSV file into a Markdown table.",
        "params": [
            {"name": "path", "type": "string", "description": "CSV file in the workspace", "required": true},
            {"name": "columns", "type": "array", "description": "Columns to include, in order", "required": true},
            {"name": "max_rows", "type": "integer", "description": "Most rows to include; default 20"}
        ]
    }
endfunction

function run(args)
    let columns = args["columns"]
    let table = "| " + join(columns, " | ") + " |\n|"
    for each column in columns
        table += "---|"
    next
    let done = 0
    for each row in csv_parse(file_read(args["path"]))
        if done >= get(args, "max_rows", 20) then break
        let cells = []
        for each column in columns
            cells = push(cells, row[column])
        next
        table += "\n| " + join(cells, " | ") + " |"
        done++
    next
    return table
endfunction
