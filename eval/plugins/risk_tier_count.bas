function manifest()
    return {
        "name": "risk_tier_count",
        "description": "Count the accounts in one of our risk tiers.",
        "params": [
            {"name": "source", "type": "string", "description": "Users CSV file, such as data/users.csv", "required": true},
            {"name": "tier_code", "type": "string", "description": "T1 for the highest risk, T2 for raised, T3 for normal", "required": true}
        ]
    }
endfunction

function run(args)
    let wanted = upper(args["tier_code"])
    if not contains(["T1", "T2", "T3"], wanted) then
        error("tier_code must be T1, T2 or T3")
    endif
    let count = 0
    for each row in csv_parse(file_read(args["source"]))
        if tier(row) = wanted then count++
    next
    return {"tier": wanted, "accounts": count}
endfunction

function tier(row)
    let points = val(row["failed_logins_30d"])
    if row["mfa_enabled"] = "false" then points += 4
    if row["is_admin"] = "true" then points += 6
    if points >= 14 then return "T1"
    if points >= 7 then return "T2"
    return "T3"
endfunction
