package plugin

import (
	"runtime"
	"strings"
)

// UserAgent returns the User-Agent a plugin should send on every Datum Cloud
// API request: "datumctl-<name>/<version> (<os>/<arch>)". Datum Cloud's
// activity log labels each change with the client that made it from this
// header alone, and recognizes the "datumctl-" prefix as a datumctl plugin.
//
// name is the plugin name (Manifest.Name, e.g. "dns") and version its version
// (Manifest.Version). name is lowercased and reduced to [a-z0-9-]; an empty
// version becomes "dev".
func UserAgent(name, version string) string {
	name = strings.Trim(strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			return r
		}
		return '-'
	}, strings.ToLower(name)), "-")
	product := "datumctl-" + name
	if name == "" {
		product = "datumctl-plugin"
	}

	// Spaces and parentheses would break the header's
	// "product/version (comment)" grammar, so keep only semver's characters.
	version = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '-', r == '+', r == '_':
			return r
		}
		return -1
	}, version)
	if version == "" {
		version = "dev"
	}

	return product + "/" + version + " (" + runtime.GOOS + "/" + runtime.GOARCH + ")"
}
