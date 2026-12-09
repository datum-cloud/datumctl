package plugin

import (
	"runtime"
	"testing"
)

func TestUserAgent(t *testing.T) {
	platform := " (" + runtime.GOOS + "/" + runtime.GOARCH + ")"
	tests := []struct {
		name    string
		plugin  string
		version string
		want    string
	}{
		{name: "name and version", plugin: "dns", version: "v0.1.0", want: "datumctl-dns/v0.1.0"},
		{name: "name is lowercased", plugin: "DNS", version: "v0.1.0", want: "datumctl-dns/v0.1.0"},
		{name: "name is reduced to a-z0-9-", plugin: " My_Plugin/2 ", version: "v1.2.3", want: "datumctl-my-plugin-2/v1.2.3"},
		{name: "empty name", plugin: "", version: "v1.2.3", want: "datumctl-plugin/v1.2.3"},
		{name: "empty version", plugin: "dns", version: "", want: "datumctl-dns/dev"},
		{name: "pseudo-version is kept", plugin: "dns", version: "v0.23.4-0.20261103201002-818025e9fe34+dev",
			want: "datumctl-dns/v0.23.4-0.20261103201002-818025e9fe34+dev"},
		{name: "spaces and parentheses are dropped from the version", plugin: "dns", version: "v1.2.3 (devel)",
			want: "datumctl-dns/v1.2.3devel"},
		{name: "version with nothing usable", plugin: "dns", version: "( )", want: "datumctl-dns/dev"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := UserAgent(tt.plugin, tt.version); got != tt.want+platform {
				t.Errorf("UserAgent(%q, %q) = %q, want %q", tt.plugin, tt.version, got, tt.want+platform)
			}
		})
	}
}
