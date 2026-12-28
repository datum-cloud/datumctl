package plugindispatch

import (
	"bytes"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/pflag"
	"golang.org/x/mod/semver"

	customerrors "go.datum.net/datumctl/internal/errors"
	"go.datum.net/datumctl/internal/pluginstore"
)

// commandRoute shows one plugin's command under another command's name: "datumctl <parent> <command> ..." runs
// "<plugin> <command> ...". datumctl holds the table, so no plugin can claim a name another plugin has.
type commandRoute struct {
	parent  string
	command string
	plugin  string
	short   string
	// minVersion is the oldest plugin release that has the command; empty until that release exists. A plugin whose
	// version isn't a release, such as a development build, is let through.
	minVersion string
}

// commandRoutes is the table. Trusting an issuer (Milo's iam plugin) and letting its workloads join a network
// (network-services-operator's network plugin) are one task for a customer, so both sit under "datumctl iam".
var commandRoutes = []commandRoute{
	{parent: "iam", command: "access-rule", plugin: "network", short: "Let an issuer's tokens join a network"},
}

// resolveRoute matches "<parent> [datumctl's global flags] <command> REST..." and returns the route, the plugin's
// arguments ("<command> REST..."), and the global flags found between parent and command. It matches only the first
// word after the parent, so "iam issuer create access-rule" is an issuer of that name, and an unknown flag between
// them is left for the parent's plugin to answer, since datumctl can't tell whether that flag takes a value.
func resolveRoute(globals *pflag.FlagSet, args []string) (commandRoute, []string, []globalFlagValue, bool) {
	if len(args) < 2 {
		return commandRoute{}, nil, nil, false
	}
	for _, r := range commandRoutes {
		if args[0] != r.parent {
			continue
		}
		values, rest, err := splitGlobalFlags(globals, args[1:])
		if err != nil || len(rest) == 0 || rest[0] != r.command {
			return commandRoute{}, nil, nil, false
		}
		return r, rest, values, true
	}
	return commandRoute{}, nil, nil, false
}

// isRouteParent reports whether name has routed commands under it.
func isRouteParent(name string) bool {
	for _, r := range commandRoutes {
		if r.parent == name {
			return true
		}
	}
	return false
}

// routedPluginPath finds the plugin a route runs. It must be installed through datumctl, never only found on PATH,
// and new enough to have the command; otherwise the error says how to install or upgrade it.
func routedPluginPath(pluginsDir string, r commandRoute) (string, error) {
	install := fmt.Sprintf("datumctl plugin install %s", r.plugin)
	path, managed, err := FindPlugin(r.plugin, pluginsDir)
	if err != nil || !managed {
		return "", customerrors.NewUserErrorWithHint(fmt.Sprintf(
			"'datumctl %s %s' comes from the %s plugin, which isn't installed.", r.parent, r.command, r.plugin),
			"Install it with: "+install)
	}
	if m, err := pluginstore.Load(pluginsDir); err != nil || m.Plugins[r.plugin] == nil || m.Plugins[r.plugin].SHA256 == "" {
		// An install with no recorded digest predates this route, and can't be checked.
		return "", customerrors.NewUserErrorWithHint(fmt.Sprintf(
			"'datumctl %s %s' needs the %s plugin installed through datumctl with a recorded digest.", r.parent, r.command, r.plugin),
			"Reinstall it with: "+install)
	}
	if err := VerifyManagedPluginIntegrity(pluginsDir, r.plugin, path); err != nil {
		return "", routeFailure(r, err)
	}
	if version, recorded := installedVersions(pluginsDir, r.plugin); olderThan(version, r.minVersion) {
		hint := "Upgrade it with: datumctl plugin upgrade " + r.plugin
		if !olderThan(recorded, r.minVersion) {
			// "plugin upgrade" goes by the recorded version, so it would call this plugin up to date.
			hint = "Reinstall it with: " + install
		}
		return "", customerrors.NewUserErrorWithHint(fmt.Sprintf(
			"'datumctl %s %s' needs the %s plugin %s or later, and %s is installed.", r.parent, r.command, r.plugin, r.minVersion, version),
			hint)
	}
	return path, nil
}

// routeFailure ends a routed command with err, as a user error, so the root never falls back to running the parent's
// plugin with the routed command's arguments.
func routeFailure(r commandRoute, err error) error {
	if _, ok := customerrors.IsUserError(err); ok {
		return err
	}
	return customerrors.NewUserError(fmt.Sprintf("'datumctl %s %s' (the %s plugin): %v", r.parent, r.command, r.plugin, err))
}

// helpOnly reports whether args, once datumctl's own flags and the help flags are set aside, name no command, as in
// "iam --project p --help": only then is the parent's own help shown, with the routed commands after it.
func helpOnly(globals *pflag.FlagSet, args []string) bool {
	var rest []string
	for _, a := range args {
		if a != "--help" && a != "-h" {
			rest = append(rest, a)
		}
	}
	_, rest, err := splitGlobalFlags(globals, rest)
	return err == nil && onlyFlags(rest)
}

// installedVersions returns the plugin's version and the one datumctl recorded at install, each with a leading "v".
// They can differ: "plugin install name@version" records the version asked for, while the archive is always the
// catalog's current one. So the version is the one the binary itself reported when it was installed, and the recorded
// one stands in only when the binary reported none.
func installedVersions(pluginsDir, name string) (version, recorded string) {
	m, err := pluginstore.Load(pluginsDir)
	if err != nil || m.Plugins[name] == nil {
		return "", ""
	}
	withV := func(v string) string {
		if v != "" && !strings.HasPrefix(v, "v") {
			return "v" + v
		}
		return v
	}
	recorded = withV(m.Plugins[name].Version)
	if manifest := m.Plugins[name].Manifest; manifest != nil {
		if v := withV(manifest.Version); semver.IsValid(v) {
			return v, recorded
		}
	}
	return recorded, recorded
}

// olderThan reports whether version is a release older than minimum. A version that isn't a release, such as a
// development build's, never is, and neither is any version when there is no minimum.
func olderThan(version, minimum string) bool {
	return minimum != "" && semver.IsValid(version) && semver.Prerelease(version) == "" && semver.Compare(version, minimum) < 0
}

// onlyFlags reports whether args name no command, as in "iam --help": only then is the parent's own help shown.
func onlyFlags(args []string) bool {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return false
		}
	}
	return true
}

// printRoutes lists the commands other plugins show under parent, after parent's own help.
func printRoutes(w io.Writer, pluginsDir, parent string) {
	var b strings.Builder
	for _, r := range commandRoutes {
		if r.parent != parent {
			continue
		}
		owner := fmt.Sprintf("from the %s plugin", r.plugin)
		if _, managed, err := FindPlugin(r.plugin, pluginsDir); err != nil || !managed {
			owner = fmt.Sprintf("install the %s plugin: datumctl plugin install %s", r.plugin, r.plugin)
		}
		fmt.Fprintf(&b, "  %-13s %s (%s)\n", r.command, r.short, owner)
	}
	if b.Len() > 0 {
		_, _ = fmt.Fprintf(w, "\nAlso under %s:\n%s", parent, b.String())
	}
}

// withRouteCompletions adds the routed commands matching toComplete to a plugin's completion output, before the
// directive line cobra ends it with.
func withRouteCompletions(out []byte, parent, toComplete string) []byte {
	var extra strings.Builder
	for _, r := range commandRoutes {
		if r.parent == parent && strings.HasPrefix(r.command, toComplete) {
			fmt.Fprintf(&extra, "%s\t%s\n", r.command, r.short)
		}
	}
	if extra.Len() == 0 {
		return out
	}
	lines := bytes.SplitAfter(out, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if bytes.HasPrefix(lines[i], []byte(":")) {
			head := bytes.Join(lines[:i], nil)
			return append(append(head, []byte(extra.String())...), bytes.Join(lines[i:], nil)...)
		}
	}
	return append(out, []byte(extra.String())...)
}

// mayRun reports whether a plugin passes the checks ForwardPlugin makes before it runs one.
func mayRun(pluginsDir, name, path string, managed bool) bool {
	if managed {
		return VerifyManagedPluginIntegrity(pluginsDir, name, path) == nil
	}
	if abs, err := filepath.EvalSymlinks(path); err == nil {
		path = abs
	}
	return pluginstore.IsTrusted(pluginsDir, name, path)
}
