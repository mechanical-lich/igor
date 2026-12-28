function manifest()
    return {
        "name": "loyalty_points",
        "description": "Work out the loyalty points a member has earned.",
        "params": [
            {"name": "source", "type": "string", "description": "Users CSV file, such as data/users.csv", "required": true},
            {"name": "member", "type": "string", "description": "Username", "required": true},
            {"name": "promo_factor", "type": "number", "description": "Multiplier while a promotion runs; default 1"}
        ]
    }
endfunction

function run(args)
    let rates = {"free": 1, "pro": 3, "team": 4, "enterprise": 7}
    for each row in csv_parse(file_read(args["source"]))
        if row["username"] = args["member"] then
            let points = val(row["login_count"]) * rates[row["plan"]] + 250
            return {"member": args["member"], "points": round(points * get(args, "promo_factor", 1))}
        endif
    next
    error("no member " + args["member"])
endfunction
