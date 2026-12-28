function manifest()
    return {
        "name": "signup_trend",
        "description": "Count sign-ups per month, for one year or for all of them.",
        "params": [
            {"name": "source", "type": "string", "description": "Users CSV file", "required": true},
            {"name": "year", "type": "integer", "description": "Only this year; default all years"}
        ]
    }
endfunction

function run(args)
    let months = {}
    for each row in csv_parse(file_read(args["source"]))
        let month = left(row["signup_at"], 7)
        if has(args, "year") and left(month, 4) <> str(args["year"]) then continue
        months[month] = get(months, month, 0) + 1
    next
    return months
endfunction
