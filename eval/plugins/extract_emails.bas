function manifest()
    return {
        "name": "extract_emails",
        "description": "List the different e-mail addresses found in a text file.",
        "params": [
            {"name": "path", "type": "string", "description": "File to search", "required": true},
            {"name": "domain", "type": "string", "description": "Only addresses at this domain"}
        ]
    }
endfunction

function run(args)
    let text = file_read(args["path"])
    for each mark in [",", ";", "<", ">", "(", ")", "\n", "\t", "|"]
        text = replace(text, mark, " ")
    next
    let found = {}
    for each word in split(text, " ")
        if instr(word, "@") < 2 or instr(word, ".") = 0 then continue
        if has(args, "domain") and not endswith(lower(word), "@" + lower(args["domain"])) then continue
        found[lower(word)] = true
    next
    return sort(keys(found))
endfunction
