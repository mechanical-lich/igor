function manifest()
    return {
        "name": "business_days",
        "description": "Count the working days between two dates, both included.",
        "params": [
            {"name": "start", "type": "string", "description": "First date", "required": true},
            {"name": "finish", "type": "string", "description": "Last date", "required": true},
            {"name": "holidays", "type": "array", "description": "Dates to leave out, such as [\"2026-12-25\"]"}
        ]
    }
endfunction

function run(args)
    let holidays = get(args, "holidays", [])
    let count = 0
    for i = 0 to date_diff(args["start"], args["finish"], "days")
        let day = date_format(date_add(args["start"], i, "days"), "YYYY-MM-DD")
        if date_part(day, "weekday") <= 5 and not contains(holidays, day) then count++
    next
    return count
endfunction
