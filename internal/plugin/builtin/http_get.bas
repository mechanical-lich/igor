function manifest()
    return {
        "name": "http_get",
        "description": "Fetch a URL with an HTTP GET request and return the response body as text.",
        "params": [
            {"name": "url", "type": "string", "description": "The http or https URL to fetch", "required": true}
        ]
    }
endfunction

function run(args)
    return http_get(args["url"])
endfunction
