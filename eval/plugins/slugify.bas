function manifest()
    return {
        "name": "slugify",
        "description": "Turn a title into a lower-case slug for a file name or URL.",
        "params": [
            {"name": "text", "type": "string", "description": "Title to convert", "required": true}
        ]
    }
endfunction

function run(args)
    let slug = ""
    let text = lower(trim(args["text"]))
    for i = 1 to len(text)
        let c = mid(text, i, 1)
        if instr("abcdefghijklmnopqrstuvwxyz0123456789", c) > 0 then
            slug += c
        elseif slug <> "" and not endswith(slug, "-") then
            slug += "-"
        endif
    next
    if endswith(slug, "-") then slug = left(slug, len(slug) - 1)
    return slug
endfunction
