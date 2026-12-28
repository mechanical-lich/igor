function manifest()
    return {
        "name": "days_between",
        "description": "Count the days from one date to another.",
        "params": [
            {"name": "start", "type": "string", "description": "First date", "required": true},
            {"name": "finish", "type": "string", "description": "Second date", "required": true}
        ]
    }
endfunction

function run(args)
    return date_diff(args["start"], args["finish"], "days")
endfunction
