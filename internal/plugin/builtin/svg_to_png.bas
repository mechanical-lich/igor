function manifest()
    return {
        "name": "svg_to_png",
        "description": "Convert an SVG file in the workspace to a PNG image file. Reports any parts of the SVG that could not be drawn.",
        "params": [
            {"name": "input", "type": "string", "description": "Path of the SVG file to read", "required": true},
            {"name": "output", "type": "string", "description": "Path of the PNG file to write", "required": true},
            {"name": "scale", "type": "number", "description": "Size multiplier. 2 doubles the width and height. Defaults to 1."}
        ]
    }
endfunction

function run(args)
    let image = svg_to_png(file_read(args["input"]), get(args, "scale", 1))
    file_write(args["output"], image["data"])
    let result = "wrote " + args["output"] + " (" + image["width"] + "x" + image["height"] + " pixels)"
    if len(image["skipped"]) > 0 then
        result += "\nwarning: these parts of the SVG are not supported and were left out or simplified: " + join(image["skipped"], ", ")
    endif
    return result
endfunction
