function manifest()
    return {
        "name": "percent_change",
        "description": "Work out by how many percent a number went up or down.",
        "params": [
            {"name": "before", "type": "number", "description": "Old value", "required": true},
            {"name": "after", "type": "number", "description": "New value", "required": true},
            {"name": "digits", "type": "integer", "description": "Decimal places; default 1"}
        ]
    }
endfunction

function run(args)
    if args["before"] = 0 then error("before must not be 0")
    return round((args["after"] - args["before"]) * 100.0 / args["before"], get(args, "digits", 1))
endfunction
