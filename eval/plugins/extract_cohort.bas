function manifest()
    return {
        "name": "extract_cohort",
        "description": "Save the accounts of one marketing cohort to a CSV file.",
        "params": [
            {"name": "source", "type": "string", "description": "Users CSV file, such as data/users.csv", "required": true},
            {"name": "cohort_code", "type": "string", "description": "champions, sleepers or newcomers", "required": true},
            {"name": "out_file", "type": "string", "description": "CSV file to write", "required": true}
        ]
    }
endfunction

function run(args)
    let picked = []
    for each row in csv_parse(file_read(args["source"]))
        if belongs(row, lower(args["cohort_code"])) then
            picked = push(picked, {"username": row["username"], "plan": row["plan"], "country": row["country"]})
        endif
    next
    file_write(args["out_file"], csv_stringify(picked, ["username", "plan", "country"]))
    return "wrote the cohort to " + args["out_file"]
endfunction

function belongs(row, cohort)
    let logins = val(row["login_count"])
    if cohort = "champions" then
        return logins >= 500 and row["is_active"] = "true"
    elseif cohort = "sleepers" then
        return logins >= 200 and date_diff(row["last_login_at"], "2026-12-01T00:00:00Z", "days") >= 45
    elseif cohort = "newcomers" then
        return date_diff("2026-09-01T00:00:00Z", row["signup_at"], "seconds") >= 0
    endif
    error("cohort_code must be champions, sleepers or newcomers")
endfunction
