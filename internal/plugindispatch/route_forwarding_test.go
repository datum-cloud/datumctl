package plugindispatch

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	customerrors "go.datum.net/datumctl/internal/errors"
	"go.datum.net/datumctl/internal/pluginstore"
)

const (
	forwardingChildEnv = "DATUMCTL_TEST_FORWARDING_DIR"
	fellThrough        = "left to the root command"
)

// installScripts installs managed plugins that print their name, the scope
// datumctl gave them, and their arguments.
func installScripts(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	m := &pluginstore.Manifest{Plugins: map[string]*pluginstore.InstalledPlugin{}}
	for _, name := range names {
		path := filepath.Join(dir, name)
		script := "#!/bin/sh\necho \"" + name + " project=$DATUM_PROJECT session=$DATUM_SESSION args=$*\"\n"
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		m.Plugins[name] = &pluginstore.InstalledPlugin{Source: "catalog", Version: "v1.0.0", SHA256: sha256HexFile(t, path)}
	}
	writeManifest(t, dir, m)
	return dir
}

// modify changes an installed plugin's file, as if it were replaced after the
// install was recorded.
func modify(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho modified plugin ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// forward runs the forwarding steps on args as root.go does. It uses a child
// process, since they replace or exit the process they run in.
func forward(t *testing.T, pluginsDir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestForwardingChild$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), forwardingChildEnv+"="+pluginsDir)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run %v: %v", args, err)
	}
	return string(out)
}

// TestForwardingChild is the child process that forward starts. Its active
// session is ovProd, which has no project; ovStaging has one.
func TestForwardingChild(t *testing.T) {
	dir := os.Getenv(forwardingChildEnv)
	if dir == "" {
		t.Skip("only runs as forward's child process")
	}
	factory := setupPluginOverrideEnv(t)
	os.Args = append([]string{"datumctl"}, os.Args[slices.Index(os.Args, "--")+1:]...)
	root := buildMinimalCobraTree()
	if root.PersistentFlags().Lookup("project") == nil {
		factory.AddFlags(root.PersistentFlags())
	}
	// As in root.go: an error from the first two is a warning, and only a user
	// error from ForwardPlugin ends the command. After any other, the root
	// command runs, and would run the parent's plugin.
	if err := ForwardCompletion(dir, root, factory); err != nil {
		_, _ = os.Stderr.WriteString("warning: " + err.Error() + "\n")
	}
	if err := ForwardHelp(dir, root); err != nil {
		_, _ = os.Stderr.WriteString("warning: " + err.Error() + "\n")
	}
	if err := ForwardPlugin(dir, root, factory); err != nil {
		if _, ok := customerrors.IsUserError(err); ok {
			_, _ = os.Stderr.WriteString("error: " + err.Error() + "\n")
			os.Exit(1)
		}
	}
	_, _ = os.Stderr.WriteString(fellThrough + "\n")
	os.Exit(1)
}

func TestForwardRoute_runsTheOwnerInTheChosenScope(t *testing.T) {
	dir := installScripts(t, "iam", "network")
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no flags", []string{"iam", "access-rule", "list"},
			"network project= session=" + ovProd + " args=access-rule list"},
		{"--project before iam", []string{"--project", "a", "iam", "access-rule", "list"},
			"network project=a session=" + ovProd + " args=access-rule list"},
		{"--project after iam", []string{"iam", "--project", "b", "access-rule", "list"},
			"network project=b session=" + ovProd + " args=access-rule list"},
		{"--project in both places", []string{"--project", "a", "iam", "--project=b", "access-rule", "list"},
			"network project=b session=" + ovProd + " args=access-rule list"},
		{"--session after iam", []string{"iam", "--session", ovStaging, "access-rule", "list"},
			"network project=proj-staging session=" + ovStaging + " args=access-rule list"},
		{"the owner's own flags", []string{"iam", "access-rule", "list", "--project", "c", "-o", "json"},
			"network project= session=" + ovProd + " args=access-rule list --project c -o json"},
		{"an issuer named access-rule", []string{"iam", "issuer", "create", "access-rule"},
			"iam project= session=" + ovProd + " args=issuer create access-rule"},
		{"an unknown flag before the command", []string{"iam", "-o", "json", "access-rule", "list"},
			"iam project= session=" + ovProd + " args=-o json access-rule list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.TrimSpace(forward(t, dir, tc.args...)); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestForwardRoute_helpAndCompletion(t *testing.T) {
	dir := installScripts(t, "iam", "network")
	const listed = "Also under iam:\n  access-rule"
	for _, tc := range []struct {
		name     string
		args     []string
		want     []string
		unwanted string
	}{
		{"iam's help lists the command", []string{"iam", "--help"}, []string{"iam project=", listed}, ""},
		{"a bare iam lists it too", []string{"iam"}, []string{"iam project=", listed}, ""},
		{"a project before --help", []string{"iam", "--project", "p", "--help"}, []string{"args=--project p --help", listed}, ""},
		{"a subcommand's help doesn't", []string{"iam", "issuer", "--help"}, []string{"args=issuer --help"}, listed},
		{"its own help is the owner's", []string{"iam", "--project", "b", "access-rule", "--help"},
			[]string{"network project=", "args=access-rule --help"}, listed},
		{"completing iam offers it", []string{"__complete", "iam", "acc"}, []string{"args=__complete acc", "\naccess-rule\t"}, ""},
		{"another prefix doesn't", []string{"__complete", "iam", "iss"}, []string{"args=__complete iss"}, "access-rule"},
		{"completing its verbs is the owner's", []string{"__complete", "iam", "--project", "b", "access-rule", ""},
			[]string{"network project=b", "args=__complete access-rule"}, "iam project="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := forward(t, dir, tc.args...)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("got %q, want it to contain %q", got, want)
				}
			}
			if tc.unwanted != "" && strings.Contains(got, tc.unwanted) {
				t.Errorf("got %q, which contains %q", got, tc.unwanted)
			}
		})
	}
}

func TestForwardRoute_modifiedPluginNeverRuns(t *testing.T) {
	const refusal = "has been modified since install"
	for _, tc := range []struct {
		name     string
		modified string
		args     []string
		want     string
	}{
		{"a bare iam, which the root command refuses", "iam", []string{"iam"}, fellThrough},
		{"the routed command", "network", []string{"iam", "access-rule", "list"}, "plugin network binary " + refusal},
		{"its help", "network", []string{"iam", "access-rule", "--help"}, "plugin network binary " + refusal},
		{"its completion", "network", []string{"__complete", "iam", "access-rule", ""}, fellThrough},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := installScripts(t, "iam", "network")
			modify(t, dir, tc.modified)
			got := forward(t, dir, tc.args...)
			if strings.Contains(got, "modified plugin ran") || !strings.Contains(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestForwardRoute_failureNeverRunsTheParent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, dir string)
		args  []string
		want  string
	}{
		{"a flag value datumctl rejects", nil,
			[]string{"iam", "--platform-wide=maybe", "access-rule", "list"}, "invalid syntax"},
		{"a session that doesn't exist", nil,
			[]string{"iam", "--session", "nosuch", "access-rule", "list"}, "nosuch"},
		{"a plugin that can't start", func(t *testing.T, dir string) {
			path := filepath.Join(dir, "network")
			if err := os.WriteFile(path, []byte("#!/no/such/interpreter\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			m, err := pluginstore.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			m.Plugins["network"].SHA256 = sha256HexFile(t, path)
			writeManifest(t, dir, m)
		}, []string{"iam", "access-rule", "list"}, "no such file or directory"},
		{"an install with no digest", func(t *testing.T, dir string) {
			m, err := pluginstore.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			m.Plugins["network"].SHA256 = ""
			writeManifest(t, dir, m)
		}, []string{"iam", "access-rule", "list"}, "datumctl plugin install network"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := installScripts(t, "iam", "network")
			if tc.setup != nil {
				tc.setup(t, dir)
			}
			got := forward(t, dir, tc.args...)
			if strings.Contains(got, fellThrough) || !strings.HasPrefix(got, "error: ") || !strings.Contains(got, tc.want) {
				t.Errorf("got %q, want an error with %q", got, tc.want)
			}
		})
	}
}

func TestForwardRoute_untrustedParentIsLeftToTheRootCommand(t *testing.T) {
	pathDir := t.TempDir()
	modify(t, pathDir, "datumctl-iam")
	t.Setenv("PATH", pathDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if got := strings.TrimSpace(forward(t, t.TempDir(), "iam")); got != fellThrough {
		t.Errorf("got %q, want %q", got, fellThrough)
	}
}

func TestForwardRoute_needsOnlyTheOwner(t *testing.T) {
	got := forward(t, installScripts(t, "network"), "iam", "access-rule", "list")
	if !strings.HasPrefix(got, "network ") {
		t.Errorf("without iam installed: got %q", got)
	}
	for _, args := range [][]string{{"iam", "access-rule", "list"}, {"iam", "access-rule", "--help"}} {
		got := forward(t, installScripts(t, "iam"), args...)
		if strings.Count(got, "datumctl plugin install network") != 1 {
			t.Errorf("%v without network installed: got %q, want the install command once", args, got)
		}
	}
}
