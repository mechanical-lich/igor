function manifest()
    return {
        "name": "cohort_value",
        "description": "Add up what the accounts in a cohort file are worth, by our rate card.",
        "params": [
            {"name": "cohort_file", "type": "string", "description": "CSV written by extract_cohort", "required": true},
            {"name": "billing_cycle", "type": "string", "description": "monthly or yearly; default monthly"}
        ]
    }
endfunction

function run(args)
    let rates = {"free": 0, "pro": 19, "team": 85, "enterprise": 640}
    let total = 0
    for each row in csv_parse(file_read(args["cohort_file"]))
        total += rates[row["plan"]]
    next
    if get(args, "billing_cycle", "monthly") = "yearly" then
        total = total * 10
    endif
    return {"billing_cycle": get(args, "billing_cycle", "monthly"), "value": total}
endfunction
