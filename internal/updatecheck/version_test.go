package updatecheck

import "testing"

func TestIsDevBuild(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		// Releases.
		{"v0.25.0", false},
		{"v1.2.3", false},
		{"v0.26.0-rc.1", false},
		// Packager-stamped rebuilds of a release are still releases.
		{"v0.25.0+dfsg", false},
		{"v0.25.0+nixpkgs", false},
		// Dev-marker build metadata on a release-shaped version.
		{"v0.25.0+dev", true},
		{"v0.25.0+dirty", true},
		{"v0.25.0+e1c9f9df-dev", true},
		// A date-stamped tag is not a Go pseudo-version.
		{"v0.26.0-20261202054330-e1c9f9dfd033", false},
		// Go pseudo-versions: untagged nix builds and post-tag commits.
		{"v0.0.0-20261202054330-e1c9f9dfd033", true},
		{"v0.23.4-0.20261103201002-818025e9fe34", true},
		{"v0.23.4-0.20261103201002-818025e9fe34+dev", true},
		{"v0.0.0-20261202054330-e1c9f9dfd033+dev", true},
		// Pseudo-versions based on an RC tag.
		{"v0.26.0-rc.1.0.20261202054330-e1c9f9dfd033", true},
		// All-zero base with any suffix is never a release.
		{"v0.0.0", true},
		{"v0.0.0-dev", true},
		{"v0.0.0-local", true},
		{"v0.0.0+e1c9f9df", true},
		{"v0.0.0+e1c9f9df-dev", true},
		// Unparseable placeholders.
		{"v0.0.0-master+$Format:%H$", true},
	}
	for _, c := range cases {
		if got := isDevBuild(c.version); got != c.want {
			t.Errorf("isDevBuild(%q) = %v, want %v", c.version, got, c.want)
		}
	}
}

func TestShouldSkip(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"", true},
		{"unknown", true},
		{"0.25.0", true},
		{"v0.25.0", false},
		{"v0.0.0-20261202054330-e1c9f9dfd033", true},
	}
	for _, c := range cases {
		if got := shouldSkip(c.version); got != c.want {
			t.Errorf("shouldSkip(%q) = %v, want %v", c.version, got, c.want)
		}
	}
}
