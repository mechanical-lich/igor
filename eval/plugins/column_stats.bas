function manifest()
    return {
        "name": "column_stats",
        "description": "Give the smallest, largest, average and total of a numeric CSV column.",
        "params": [
            {"name": "path", "type": "string", "description": "CSV file in the workspace", "required": true},
            {"name": "column", "type": "string", "description": "Numeric column", "required": true}
        ]
    }
endfunction

function run(args)
    let numbers = []
    for each row in csv_parse(file_read(args["path"]))
        if row[args["column"]] <> "" then
            numbers = push(numbers, val(row[args["column"]]))
        endif
    next
    if len(numbers) = 0 then return "the column is empty"
    return {"min": min(numbers), "max": max(numbers), "avg": round(avg(numbers), 2), "sum": sum(numbers)}
endfunction
