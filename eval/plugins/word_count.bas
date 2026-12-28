function manifest()
    return {
        "name": "word_count",
        "description": "Count the words in a workspace file.",
        "params": [
            {"name": "path", "type": "string", "description": "File to count", "required": true}
        ]
    }
endfunction

function run(args)
    let count = 0
    for each word in split(replace(file_read(args["path"]), "\n", " "), " ")
        if trim(word) <> "" then count++
    next
    return count
endfunction
