function manifest()
    return {
        "name": "title_case",
        "description": "Capitalise the first letter of every word.",
        "params": [
            {"name": "text", "type": "string", "description": "Text to change", "required": true}
        ]
    }
endfunction

function run(args)
    let words = []
    for each word in split(args["text"], " ")
        words = push(words, upper(left(word, 1)) + lower(mid(word, 2)))
    next
    return join(words, " ")
endfunction
