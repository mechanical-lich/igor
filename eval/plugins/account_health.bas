function manifest()
    return {
        "name": "account_health",
        "description": "Work out the health score of one account from the users CSV.",
        "params": [
            {"name": "source", "type": "string", "description": "Users CSV file, such as data/users.csv", "required": true},
            {"name": "acct_ref", "type": "string", "description": "Username of the account", "required": true}
        ]
    }
endfunction

function run(args)
    for each row in csv_parse(file_read(args["source"]))
        if row["username"] = args["acct_ref"] then
            return {"account": row["username"], "health": health(row)}
        endif
    next
    error("no account " + args["acct_ref"])
endfunction

function health(row)
    let score = 40
    score += min(int(val(row["login_count"]) / 25.0), 30)
    score -= val(row["failed_logins_30d"]) * 3
    if row["mfa_enabled"] = "true" then score += 20
    if row["is_active"] = "false" then score -= 25
    return score
endfunction
