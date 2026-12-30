function manifest()
    return {
        "name": "shipping_cost",
        "description": "Cost of sending a parcel: 4.50 per started kilogram, plus 12% for express.",
        "params": [
            {"name": "weight_kg", "type": "number", "description": "Weight of the parcel in kilograms", "required": true},
            {"name": "express", "type": "boolean", "description": "Whether to send it express; default false"}
        ]
    }
endfunction

function run(args)
    let weight = args["weight_kg"]
    let total = 0
    for kg = 1 to ceil(weight)
        let total = total + 4.5
    next
    if get(args, "express", false) then total = total * 1.12
    return round(total, 2)
endfunction
