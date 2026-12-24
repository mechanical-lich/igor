function manifest()
    return {
        "name": "export_csv",
        "description": "Write rows of data to a CSV file in the workspace, with a header row and correct quoting.",
        "params": [
            {"name": "path", "type": "string", "description": "Path of the CSV file to write", "required": true},
            {"name": "rows", "type": "array", "description": "The rows, each an object keyed by column name, such as [{\"name\": \"Ada\", \"age\": 36}]. Rows may instead be arrays of values.", "required": true},
            {"name": "columns", "type": "array", "description": "Column names in the order to write them. Without this, columns are in alphabetical order."}
        ]
    }
endfunction

function run(args)
    let rows = from_json(args["rows"])
    file_write(args["path"], csv_stringify(rows, from_json(get(args, "columns", []))))
    return "wrote " + len(rows) + " rows to " + args["path"]
endfunction

' Models sometimes send a list as JSON text instead of a real list.
function from_json(value)
    if typeof(value) = "string" then
        return json_parse(value)
    endif
    return value
endfunction
