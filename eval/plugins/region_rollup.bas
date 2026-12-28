function manifest()
    return {
        "name": "region_rollup",
        "description": "Count users and add up their logins in one of our sales regions.",
        "params": [
            {"name": "source", "type": "string", "description": "Users CSV file, such as data/users.csv", "required": true},
            {"name": "region_key", "type": "string", "description": "Sales region: maple, tulip, channel or lotus", "required": true},
            {"name": "active_only", "type": "boolean", "description": "Leave out inactive accounts; default false"}
        ]
    }
endfunction

function run(args)
    let regions = {"maple": ["US", "CA", "BR"], "tulip": ["DE", "NL"], "channel": ["GB", "FR"], "lotus": ["IN", "JP", "AU"]}
    let key = lower(args["region_key"])
    if not has(regions, key) then
        error("region_key must be maple, tulip, channel or lotus")
    endif
    let users = 0
    let logins = 0
    for each row in csv_parse(file_read(args["source"]))
        if not contains(regions[key], row["country"]) then continue
        if get(args, "active_only", false) and row["is_active"] = "false" then continue
        users++
        logins += val(row["login_count"])
    next
    return {"region": key, "users": users, "logins": logins}
endfunction
