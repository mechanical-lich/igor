package server

import "github.com/mechanical-lich/igor/internal/plugin"

// version is an approval of which only the fingerprint matters.
func version(fingerprint string) plugin.Version { return plugin.Version{Fingerprint: fingerprint} }
