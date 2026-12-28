function manifest()
    return {
        "name": "document_ref",
        "description": "Build the reference code of a document, by our naming rules.",
        "params": [
            {"name": "title", "type": "string", "description": "Title of the document", "required": true},
            {"name": "owner_unit", "type": "string", "description": "Team that owns it: finance, people or product", "required": true},
            {"name": "issued_on", "type": "string", "description": "Date of issue", "required": true}
        ]
    }
endfunction

function run(args)
    let units = {"finance": "FN", "people": "PX", "product": "QD"}
    let unit = lower(args["owner_unit"])
    if not has(units, unit) then
        error("owner_unit must be finance, people or product")
    endif
    let initials = ""
    for each word in split(trim(args["title"]), " ")
        initials += upper(left(word, 1))
    next
    let size = right("0" + str(len(trim(args["title"]))), 2)
    return units[unit] + "-" + date_format(args["issued_on"], "YYMM") + "-" + initials + size
endfunction
