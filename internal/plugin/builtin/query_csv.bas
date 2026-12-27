function manifest()
    return {
        "name": "query_csv",
        "description": "Answer a question about a CSV file: filter its rows, then list them, or count, sum, average, min or max them, per group if wanted. Always covers the whole file. With only path: the columns, 5 sample rows and the number of rows.",
        "params": [
            {"name": "path", "type": "string", "description": "CSV file in the workspace", "required": true},
            {"name": "where", "type": "array", "description": "Filters, which must all match: [{\"column\": \"age\", \"op\": \">=\", \"value\": 18}]. op: = != < <= > >= contains empty not_empty. Numbers compare as numbers, ISO dates as dates (earlier < later; a day alone means its start), other text exactly, case included."},
            {"name": "columns", "type": "array", "description": "Columns to list; default all"},
            {"name": "aggregate", "type": "string", "description": "count, sum, avg, min or max, instead of listing rows"},
            {"name": "aggregate_column", "type": "string", "description": "Column to sum, avg, min or max"},
            {"name": "group_by", "type": "array", "description": "Columns to aggregate per value of; largest result first unless sort is given"},
            {"name": "sort", "type": "string", "description": "Column to sort by, or the aggregate's name when grouping"},
            {"name": "descending", "type": "boolean", "description": "Largest first; default false"},
            {"name": "limit", "type": "integer", "description": "Most rows or groups to return; default 20"}
        ]
    }
endfunction

' The work is done in Go, in csvquery.go. All the arguments are passed on, so
' that a misspelled one is reported rather than ignored.
function run(args)
    return csv_query(file_read(args["path"]), args)
endfunction
