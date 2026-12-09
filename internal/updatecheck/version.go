package updatecheck

import (
	"regexp"
	"strings"

	"golang.org/x/mod/semver"
)

// isNewer returns true when latest is a strictly newer semantic version than
// current. Both inputs must be vX.Y.Z[-suffix]. Invalid inputs result in
// false (no warning shown).
func isNewer(current, latest string) bool {
	if !semver.IsValid(current) || !semver.IsValid(latest) {
		return false
	}
	return semver.Compare(latest, current) > 0
}

// postTagPseudo matches the "0.<14-digit timestamp>-<12 hex sha>" trailer a
// Go pseudo-version carries in its prerelease after the last tag:
// v0.23.4-0.20261103201002-818025e9fe34, and v0.26.0-rc.1.0.20261103201002-818025e9fe34
// after an RC tag. The bare "<timestamp>-<sha>" form (no "0." segment) is Go's
// pseudo-version shape only for an all-zero base, which isDevBuild rejects
// before consulting this regex, so a date-stamped release tag such as
// v0.26.0-20261103201002-818025e9fe34 is not mistaken for a dev build.
var postTagPseudo = regexp.MustCompile(`(^|\.)0\.\d{14}-[0-9a-f]{12}$`)

// isDevBuild reports whether v is a development or non-release build rather
// than a tagged release. Plain vX.Y.Z is a release; a packager-stamped
// vX.Y.Z+meta is still a release unless the metadata itself marks a dev
// build. Anything with an all-zero base (v0.0.0, v0.0.0-dev, v0.0.0+<sha>),
// Go pseudo-version prerelease, +dev/+dirty metadata, or an unparseable
// string is a dev build and should not prompt the user to "upgrade".
func isDevBuild(v string) bool {
	if !semver.IsValid(v) {
		// Covers component-base's compiled-in placeholder
		// (v0.0.0-master+$Format:%H$), whose $ characters make it
		// unparseable.
		return true
	}
	prerelease := semver.Prerelease(v) // "-…" including the dash, or ""
	build := semver.Build(v)          // "+…" including the plus, or ""
	base := v[:len(v)-len(prerelease)-len(build)]
	if base == "v0.0.0" {
		// Nix builds of an untagged commit (v0.0.0-<ts>-<sha>), the
		// internal/version fallback (v0.0.0+<sha>[-dev]), and plain
		// v0.0.0.
		return true
	}
	if build != "" {
		meta := strings.TrimPrefix(build, "+")
		if meta == "dev" || meta == "dirty" ||
			strings.HasSuffix(meta, "-dev") || strings.HasSuffix(meta, "-dirty") {
			return true
		}
		// Anything else (v0.25.0+dfsg, v0.25.0+nixpkgs) is a
		// packager-stamped rebuild of a release; still release.
	}
	return postTagPseudo.MatchString(strings.TrimPrefix(prerelease, "-"))
}
