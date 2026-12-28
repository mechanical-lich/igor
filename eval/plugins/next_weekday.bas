function manifest()
    return {
        "name": "next_weekday",
        "description": "Find the next date that falls on a given day of the week.",
        "params": [
            {"name": "after", "type": "string", "description": "Date to start from", "required": true},
            {"name": "weekday", "type": "integer", "description": "1 for Monday to 7 for Sunday", "required": true}
        ]
    }
endfunction

function run(args)
    for i = 1 to 7
        let day = date_add(args["after"], i, "days")
        if date_part(day, "weekday") = args["weekday"] then
            return date_format(day, "YYYY-MM-DD")
        endif
    next
    error("weekday must be from 1 to 7")
endfunction
