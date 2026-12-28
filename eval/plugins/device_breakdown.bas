function manifest()
    return {
        "name": "device_breakdown",
        "description": "Count users by the device they last used.",
        "params": [
            {"name": "source", "type": "string", "description": "Users CSV file", "required": true},
            {"name": "plan", "type": "string", "description": "Only users on this plan; default all"}
        ]
    }
endfunction

function run(args)
    let devices = {}
    for each row in csv_parse(file_read(args["source"]))
        if has(args, "plan") and row["plan"] <> args["plan"] then continue
        devices[row["last_device"]] = get(devices, row["last_device"], 0) + 1
    next
    return devices
endfunction
