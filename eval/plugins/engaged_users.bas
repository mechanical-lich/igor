function manifest()
    return {
        "name": "engaged_users",
        "description": "Count users whose engagement score reaches a floor.",
        "params": [
            {"name": "source", "type": "string", "description": "Users CSV file, such as data/users.csv", "required": true},
            {"name": "floor_score", "type": "number", "description": "Lowest engagement score to count; default 50"},
            {"name": "plan", "type": "string", "description": "Count only this plan; default all plans"}
        ]
    }
endfunction

function run(args)
    let floor_score = get(args, "floor_score", 50)
    let plan = get(args, "plan", "")
    let count = 0
    for each row in csv_parse(file_read(args["source"]))
        if plan <> "" and row["plan"] <> plan then continue
        if engagement(row) >= floor_score then count++
    next
    return {"floor_score": floor_score, "users": count}
endfunction

function engagement(row)
    let score = val(row["login_count"]) / 10.0 + val(row["avg_session_minutes"])
    if row["newsletter_opt_in"] = "true" then score += 5
    if row["beta_tester"] = "true" then score += 15
    return score
endfunction
