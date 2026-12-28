function manifest()
    return {
        "name": "line_stats",
        "description": "Count the lines of a text file and find the longest.",
        "params": [
            {"name": "path", "type": "string", "description": "File to look at", "required": true}
        ]
    }
endfunction

function run(args)
    let lines = split(file_read(args["path"]), "\n")
    let longest = 0
    let blank = 0
    for each line in lines
        longest = max(longest, len(line))
        if trim(line) = "" then blank++
    next
    return {"lines": len(lines), "blank": blank, "longest": longest}
endfunction
