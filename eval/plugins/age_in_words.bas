function manifest()
    return {
        "name": "age_in_words",
        "description": "Say how long ago a date was, in years, months and days.",
        "params": [
            {"name": "since", "type": "string", "description": "The earlier date", "required": true},
            {"name": "until", "type": "string", "description": "The later date; default today"}
        ]
    }
endfunction

function run(args)
    let until = get(args, "until", today())
    let years = date_diff(args["since"], until, "years")
    let rest = date_add(args["since"], years, "years")
    let months = date_diff(rest, until, "months")
    rest = date_add(rest, months, "months")
    return str(years) + " years, " + str(months) + " months, " + str(date_diff(rest, until, "days")) + " days"
endfunction
