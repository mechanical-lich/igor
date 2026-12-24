function manifest()
    return {
        "name": "mermaid_to_svg",
        "description": "Convert a Mermaid diagram to an SVG image file in the workspace. Give the diagram as text in diagram, or the path of a file holding it in input. For a PNG, pass the resulting file to svg_to_png.",
        "params": [
            {"name": "output", "type": "string", "description": "Path of the SVG file to write", "required": true},
            {"name": "diagram", "type": "string", "description": "Mermaid source text, such as: graph TD\n  A[Start] --> B[End]"},
            {"name": "input", "type": "string", "description": "Path of a file containing Mermaid source, instead of diagram"},
            {"name": "theme", "type": "string", "description": "default, dark, neutral, forest or base"}
        ]
    }
endfunction

function run(args)
    let source = get(args, "diagram", "")
    let input = get(args, "input", "")
    if (source = "") = (input = "") then
        error("give either diagram or input, and not both")
    endif
    if input <> "" then
        source = file_read(input)
    endif
    file_write(args["output"], mermaid_to_svg(source, get(args, "theme", "default")))
    return "wrote " + args["output"]
endfunction
