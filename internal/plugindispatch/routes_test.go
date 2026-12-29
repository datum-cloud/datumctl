package plugindispatch

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	customerrors "go.datum.net/datumctl/internal/errors"
	"go.datum.net/datumctl/internal/pluginstore"
)

func routeGlobals() *pflag.FlagSet {
	root := &cobra.Command{Use: "datumctl"}
	root.PersistentFlags().String("project", "", "")
	root.PersistentFlags().String("organization", "", "")
	return root.PersistentFlags()
}

func TestResolveRoute(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		routed     bool
		pluginArgs []string
		project    string
	}{
		{"the command after the parent", []string{"iam", "access-rule", "list"}, true, []string{"access-rule", "list"}, ""},
		{"--project between them", []string{"iam", "--project", "p", "access-rule", "list"}, true, []string{"access-rule", "list"}, "p"},
		{"--project=p between them", []string{"iam", "--project=p", "access-rule", "show", "x"}, true, []string{"access-rule", "show", "x"}, "p"},
		{"--project after the command stays the plugin's", []string{"iam", "access-rule", "list", "--project", "p"}, true, []string{"access-rule", "list", "--project", "p"}, ""},
		{"an issuer named access-rule", []string{"iam", "issuer", "create", "access-rule"}, false, nil, ""},
		{"an unknown flag between them", []string{"iam", "-o", "json", "access-rule", "list"}, false, nil, ""},
		{"the parent alone", []string{"iam"}, false, nil, ""},
		{"another parent", []string{"network", "access-rule", "list"}, false, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, pluginArgs, values, ok := resolveRoute(routeGlobals(), tc.args)
			if ok != tc.routed {
				t.Fatalf("routed %v, want %v", ok, tc.routed)
			}
			if !ok {
				return
			}
			if r.plugin != "network" || strings.Join(pluginArgs, " ") != strings.Join(tc.pluginArgs, " ") {
				t.Errorf("plugin %q args %q", r.plugin, pluginArgs)
			}
			project := ""
			for _, v := range values {
				if v.name == "project" {
					project = v.value
				}
			}
			if project != tc.project {
				t.Errorf("project %q, want %q", project, tc.project)
			}
		})
	}
}

func TestSessionAnywhereStillRoutes(t *testing.T) {
	session, args, found := splitSessionFlag([]string{"iam", "--session", "s", "access-rule", "list"})
	if !found || session != "s" {
		t.Fatalf("session %q found %v", session, found)
	}
	if _, pluginArgs, _, ok := resolveRoute(routeGlobals(), args); !ok || strings.Join(pluginArgs, " ") != "access-rule list" {
		t.Errorf("routed %v args %q", ok, pluginArgs)
	}
}

func withRoute(t *testing.T, r commandRoute) {
	t.Helper()
	prev := commandRoutes
	commandRoutes = []commandRoute{r}
	t.Cleanup(func() { commandRoutes = prev })
}

func installNetwork(t *testing.T, dir, version string) {
	t.Helper()
	path := writeFakeBinary(t, dir, "network")
	writeManifest(t, dir, &pluginstore.Manifest{Plugins: map[string]*pluginstore.InstalledPlugin{
		"network": {Source: "catalog", Version: version, SHA256: sha256HexFile(t, path)},
	}})
}

func TestRoutedPluginMustBeInstalled(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := routedPluginPath(t.TempDir(), commandRoutes[0])
	if err == nil || !strings.Contains(err.Error(), "datumctl plugin install network") {
		t.Fatalf("got %v", err)
	}
}

// A copy on PATH is no installed plugin, even the very file datumctl recorded, once the installed one is gone.
func TestRoutedPluginIsNeverTakenFromPath(t *testing.T) {
	pathDir := t.TempDir()
	path := writeFakeBinary(t, pathDir, "datumctl-network")
	t.Setenv("PATH", pathDir)
	recorded := t.TempDir()
	writeManifest(t, recorded, &pluginstore.Manifest{Plugins: map[string]*pluginstore.InstalledPlugin{
		"network": {Source: "network", Version: "v0.48.0", SHA256: sha256HexFile(t, path)},
	}})
	for name, dir := range map[string]string{"never installed": t.TempDir(), "recorded, its file gone": recorded} {
		if got, err := routedPluginPath(dir, commandRoutes[0]); err == nil || !strings.Contains(err.Error(), "isn't installed") {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}

func TestRoutedPluginVersion(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	withRoute(t, commandRoute{parent: "iam", command: "access-rule", plugin: "network", minVersion: "v1.2.0"})
	for version, ok := range map[string]bool{
		"v1.1.9": false, "1.1.9": false, "v1.2.0": true, "v1.3.0": true,
		"0.0.0-dev+abc": true, "": true, "not-a-version": true,
	} {
		t.Run(version, func(t *testing.T) {
			dir := t.TempDir()
			installNetwork(t, dir, version)
			_, err := routedPluginPath(dir, commandRoutes[0])
			if (err == nil) != ok {
				t.Errorf("err %v, want ok %v", err, ok)
			}
			if err != nil && !strings.Contains(err.Error(), "datumctl plugin upgrade network") {
				t.Errorf("err %v", err)
			}
		})
	}
}

// "plugin install name@version" records the version asked for, whatever the catalog's archive holds, so the route
// goes by what the binary reported.
func TestRoutedPluginVersionIsTheBinarys(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	withRoute(t, commandRoute{parent: "iam", command: "access-rule", plugin: "network", minVersion: "v1.2.0"})
	const upgrade, reinstall = "Upgrade it with: datumctl plugin upgrade network", "Reinstall it with: datumctl plugin install network"
	for _, tc := range []struct {
		name, recorded, reported string
		refused, hint            string
	}{
		{"both old", "v1.1.9", "v1.1.9", "v1.1.9 is installed", upgrade},
		{"recorded newer than the binary", "v1.2.0", "v1.0.0", "v1.0.0 is installed", reinstall},
		{"reported without a v", "v1.2.0", "1.0.0", "v1.0.0 is installed", reinstall},
		{"recorded older than the binary", "v1.0.0", "v1.2.0", "", ""},
		{"a build that reports no release", "v1.2.0", "dev", "", ""},
		{"an old release that reports none", "v1.1.9", "dev", "v1.1.9 is installed", upgrade},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeFakeBinary(t, dir, "network")
			writeManifest(t, dir, &pluginstore.Manifest{Plugins: map[string]*pluginstore.InstalledPlugin{
				"network": {Source: "network", Version: tc.recorded, SHA256: sha256HexFile(t, path),
					Manifest: &pluginstore.PluginManifest{Name: "network", Version: tc.reported}},
			}})
			_, err := routedPluginPath(dir, commandRoutes[0])
			if tc.refused == "" {
				if err != nil {
					t.Errorf("refused: %v", err)
				}
				return
			}
			var user *customerrors.UserError
			if !errors.As(err, &user) || !strings.Contains(user.Message, tc.refused) || user.Hint != tc.hint {
				t.Errorf("got %#v, want %q and hint %q", err, tc.refused, tc.hint)
			}
		})
	}
}

func TestPrintRoutesNamesTheOwner(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	var b bytes.Buffer
	printRoutes(&b, dir, "iam")
	if !strings.Contains(b.String(), "Also under iam:") || !strings.Contains(b.String(), "datumctl plugin install network") {
		t.Errorf("without the plugin:\n%s", b.String())
	}
	installNetwork(t, dir, "v1.0.0")
	b.Reset()
	printRoutes(&b, dir, "iam")
	if !strings.Contains(b.String(), "access-rule") || !strings.Contains(b.String(), "from the network plugin") {
		t.Errorf("with the plugin:\n%s", b.String())
	}
	b.Reset()
	printRoutes(&b, dir, "network")
	if b.Len() != 0 {
		t.Errorf("another parent: %q", b.String())
	}
}

func TestRouteCompletionsGoBeforeTheDirective(t *testing.T) {
	out := withRouteCompletions([]byte("issuer\tRegister issuers\nversion\tPrint the version\n:4\n"), "iam", "")
	want := "issuer\tRegister issuers\nversion\tPrint the version\naccess-rule\tLet an issuer's tokens join a network\n:4\n"
	if string(out) != want {
		t.Errorf("got %q", out)
	}
	if got := withRouteCompletions([]byte("issuer\n:4\n"), "iam", "iss"); string(got) != "issuer\n:4\n" {
		t.Errorf("a non-matching prefix: %q", got)
	}
	if got := withRouteCompletions([]byte(":4\n"), "iam", "acc"); !strings.HasPrefix(string(got), "access-rule\t") {
		t.Errorf("a matching prefix: %q", got)
	}
}

func TestOnlyFlags(t *testing.T) {
	for args, want := range map[string]bool{"": true, "--help": true, "-h --project=p": true, "issuer --help": false} {
		if got := onlyFlags(strings.Fields(args)); got != want {
			t.Errorf("%q: %v", args, got)
		}
	}
}

func TestRoutedPluginFailuresAreUserErrors(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	tampered := t.TempDir()
	installNetwork(t, tampered, "v1.0.0")
	if err := os.WriteFile(filepath.Join(tampered, "network"), []byte("#!/bin/sh\necho changed\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	unrecorded := t.TempDir()
	writeFakeBinary(t, unrecorded, "network")
	writeManifest(t, unrecorded, &pluginstore.Manifest{Plugins: map[string]*pluginstore.InstalledPlugin{"network": {Source: "catalog"}}})
	for name, dir := range map[string]string{"a changed binary": tampered, "no recorded digest": unrecorded} {
		_, err := routedPluginPath(dir, commandRoutes[0])
		if _, ok := customerrors.IsUserError(err); !ok {
			t.Errorf("%s: %v is not a user error, so the root would fall back to running iam", name, err)
		}
	}
}

func TestHelpOnly(t *testing.T) {
	for args, want := range map[string]bool{
		"": true, "--help": true, "--project p --help": true, "--project=p -h": true, "issuer --help": false,
	} {
		if got := helpOnly(routeGlobals(), strings.Fields(args)); got != want {
			t.Errorf("%q: %v", args, got)
		}
	}
}
