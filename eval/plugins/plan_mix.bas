function manifest()
    return {
        "name": "plan_mix",
        "description": "Show what share of users is on each plan, in percent.",
        "params": [
            {"name": "source", "type": "string", "description": "Users CSV file", "required": true}
        ]
    }
endfunction

function run(args)
    let rows = csv_parse(file_read(args["source"]))
    let counts = {}
    for each row in rows
        counts[row["plan"]] = get(counts, row["plan"], 0) + 1
    next
    let shares = {}
    for each plan in keys(counts)
        shares[plan] = round(float(counts[plan]) * 100 / len(rows), 1)
    next
    return shares
endfunction
