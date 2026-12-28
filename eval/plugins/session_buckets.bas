function manifest()
    return {
        "name": "session_buckets",
        "description": "Group users by how long their average session lasts.",
        "params": [
            {"name": "source", "type": "string", "description": "Users CSV file", "required": true},
            {"name": "bucket_minutes", "type": "integer", "description": "Width of each group in minutes; default 15"}
        ]
    }
endfunction

function run(args)
    let width = get(args, "bucket_minutes", 15)
    let buckets = {}
    for each row in csv_parse(file_read(args["source"]))
        let start = int(val(row["avg_session_minutes"]) / width) * width
        let label = str(start) + "-" + str(start + width)
        buckets[label] = get(buckets, label, 0) + 1
    next
    return buckets
endfunction
