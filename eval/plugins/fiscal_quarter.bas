function manifest()
    return {
        "name": "fiscal_quarter",
        "description": "Say which quarter of our fiscal year a date falls in.",
        "params": [
            {"name": "on_date", "type": "string", "description": "The date, such as 2026-03-14 or a full timestamp", "required": true}
        ]
    }
endfunction

' The fiscal year starts in November and is named after the year it ends in.
function run(args)
    let shifted = date_add(left(args["on_date"], 10), 2, "months")
    let quarter = int((date_part(shifted, "month") - 1) / 3) + 1
    return "FY" + date_part(shifted, "year") + " Q" + quarter
endfunction
