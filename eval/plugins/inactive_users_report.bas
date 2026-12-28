function manifest()
    return {
        "name": "inactive_users_report",
        "description": "Write a CSV of the users who have not logged in for a while.",
        "params": [
            {"name": "source", "type": "string", "description": "Users CSV file", "required": true},
            {"name": "as_of", "type": "string", "description": "Date to count back from", "required": true},
            {"name": "idle_days", "type": "integer", "description": "Days without a login; default 90"},
            {"name": "output", "type": "string", "description": "CSV file to write; default reports/inactive.csv"}
        ]
    }
endfunction

function run(args)
    let idle = []
    for each row in csv_parse(file_read(args["source"]))
        let days = date_diff(row["last_login_at"], args["as_of"], "days")
        if days >= get(args, "idle_days", 90) then
            idle = push(idle, {"username": row["username"], "email": row["email"], "days": days})
        endif
    next
    let target = get(args, "output", "reports/inactive.csv")
    file_write(target, csv_stringify(sort_by(idle, "days", true), ["username", "email", "days"]))
    return "wrote " + len(idle) + " users to " + target
endfunction
