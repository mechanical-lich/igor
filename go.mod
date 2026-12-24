module github.com/mechanical-lich/igor

go 1.26.0

require (
	github.com/mechanical-lich/mechanical-basic v1.4.1
	github.com/srwiley/oksvg v0.1.0
	github.com/srwiley/rasterx v0.0.0-20261128041338-3ef3aeed05cd
	github.com/zkrebbekx/go-mermaid v0.4.3
	golang.org/x/image v0.49.0
)

require (
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

// The language features igor relies on are not in a published release yet.
//replace github.com/mechanical-lich/mechanical-basic => ../mechanical-basic
