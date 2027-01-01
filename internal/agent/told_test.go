package agent

import "github.com/mechanical-lich/igor/internal/plugin"

// toldOf is what the instructions of an agent with these plugins go by.
func toldOf(plugins *plugin.Registry, indexed, write bool) told {
	return told{plugins, plugins.Role(), indexed, write}
}
