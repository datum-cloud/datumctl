package plugindispatch

import (
	"encoding/json"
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
	routeMinVersionEnv = "DATUMCTL_TEST_ROUTE_MIN_VERSION"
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
	return forwardWithEnv(t, pluginsDir, nil, args...)
}

// forwardWithEnv is forward with extra environment for the child.
func forwardWithEnv(t *testing.T, pluginsDir string, env []string, args ...string) string {
	t.Helper()
	out, _ := forwardWithStatus(t, pluginsDir, env, args...)
	return out
}

// forwardWithStatus is forwardWithEnv with the child's exit status too.
func forwardWithStatus(t *testing.T, pluginsDir string, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestForwardingChild$", "--"}, args...)...)
	cmd.Env = append(append(os.Environ(), forwardingChildEnv+"="+pluginsDir), env...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run %v: %v", args, err)
	}
	return string(out), cmd.ProcessState.ExitCode()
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
	if root.PersistentFlags().Lookup("error-format") == nil {
		root.PersistentFlags().String("error-format", customerrors.FormatHuman, "")
	}
	if v := os.Getenv(routeMinVersionEnv); v != "" {
		commandRoutes[0].minVersion = v
	}
	// As in root.go: an error from the first two is a warning, and only a user
	// error from ForwardPlugin ends the command, in the --error-format asked for.
	// After any other, the root command runs, and would run the parent's plugin.
	if err := ForwardCompletion(dir, root, factory); err != nil {
		_, _ = os.Stderr.WriteString("warning: " + err.Error() + "\n")
	}
	if err := ForwardHelp(dir, root); err != nil {
		_, _ = os.Stderr.WriteString("warning: " + err.Error() + "\n")
	}
	if err := ForwardPlugin(dir, root, factory); err != nil {
		if _, ok := customerrors.IsUserError(err); ok {
			customerrors.Format(os.Stderr, err, root.PersistentFlags().Lookup("error-format").Value.String(), 0)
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

func TestForwardRoute_refusalsFollowErrorFormat(t *testing.T) {
	uninstall := func(t *testing.T, dir string) {
		if err := os.Remove(filepath.Join(dir, "network")); err != nil {
			t.Fatal(err)
		}
		m, err := pluginstore.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		delete(m.Plugins, "network")
		writeManifest(t, dir, m)
	}
	unrecord := func(t *testing.T, dir string) {
		m, err := pluginstore.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		m.Plugins["network"].SHA256 = ""
		writeManifest(t, dir, m)
	}
	for _, tc := range []struct {
		name          string
		setup         func(t *testing.T, dir string)
		env           []string
		message, hint string
	}{
		{"no network plugin", uninstall, nil, "isn't installed", "Install it with: datumctl plugin install network"},
		{"a changed network plugin", func(t *testing.T, dir string) { modify(t, dir, "network") }, nil,
			"modified since install", ""},
		{"no recorded digest", unrecord, nil, "recorded digest", "Reinstall it with: datumctl plugin install network"},
		{"a network plugin too old", nil, []string{routeMinVersionEnv + "=v2.0.0"}, "v2.0.0 or later, and v1.0.0 is installed",
			"Upgrade it with: datumctl plugin upgrade network"},
	} {
		for _, args := range [][]string{
			{"--error-format", "json", "iam", "access-rule", "list"},
			{"iam", "--error-format=json", "access-rule", "list"},
		} {
			t.Run(tc.name+" "+strings.Join(args[:2], " "), func(t *testing.T) {
				dir := installScripts(t, "iam", "network")
				if tc.setup != nil {
					tc.setup(t, dir)
				}
				got, status := forwardWithStatus(t, dir, tc.env, args...)
				if status != 1 {
					t.Errorf("exit status %d, want 1", status)
				}
				var env struct {
					Error struct {
						Message string `json:"message"`
						Hint    string `json:"hint"`
					} `json:"error"`
				}
				if err := json.Unmarshal([]byte(got), &env); err != nil {
					t.Fatalf("got %q, not one JSON error: %v", got, err)
				}
				if !strings.Contains(env.Error.Message, tc.message) || env.Error.Hint != tc.hint {
					t.Errorf("got message %q and hint %q, want %q and %q", env.Error.Message, env.Error.Hint, tc.message, tc.hint)
				}
			})
		}
	}
}

// setVersion records version for the network plugin, as datumctl recorded it and as its binary reported it.
func setVersion(t *testing.T, dir, version string) {
	t.Helper()
	m, err := pluginstore.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	m.Plugins["network"].Version = version
	m.Plugins["network"].Manifest = &pluginstore.PluginManifest{Name: "network", Version: version}
	writeManifest(t, dir, m)
}

func TestForwardRoute_runsOnlyANetworkPluginThatHasTheCommand(t *testing.T) {
	const refusal = "error: 'datumctl iam access-rule' needs the network plugin v0.48.0 or later, and v0.47.3 is installed.\n" +
		"Upgrade it with: datumctl plugin upgrade network\n"
	for _, tc := range []struct {
		version string
		args    []string
		want    string
		status  int
	}{
		{"v0.47.3", []string{"iam", "access-rule", "list"}, refusal, 1},
		{"v0.47.3", []string{"iam", "--project", "p", "access-rule", "list"}, refusal, 1},
		{"v0.47.3", []string{"iam", "access-rule", "--help"}, refusal, 1},
		{"v0.47.3", []string{"network", "list"}, "network project= session=" + ovProd + " args=list\n", 0},
		{"v0.47.3", []string{"iam", "issuer", "list"}, "iam project= session=" + ovProd + " args=issuer list\n", 0},
		{"v0.48.0", []string{"iam", "access-rule", "list"}, "network project= session=" + ovProd + " args=access-rule list\n", 0},
		{"v0.48.0", []string{"iam", "--project", "p", "access-rule", "list"}, "network project=p session=" + ovProd + " args=access-rule list\n", 0},
	} {
		t.Run(tc.version+" "+strings.Join(tc.args, " "), func(t *testing.T) {
			dir := installScripts(t, "iam", "network")
			setVersion(t, dir, tc.version)
			if got, status := forwardWithStatus(t, dir, nil, tc.args...); got != tc.want || status != tc.status {
				t.Errorf("exit status %d and %q, want %d and %q", status, got, tc.status, tc.want)
			}
		})
	}
}

func TestForwardRoute_rejectedFlagFollowsErrorFormat(t *testing.T) {
	dir := installScripts(t, "iam", "network")
	got := forward(t, dir, "iam", "--platform-wide=maybe", "--error-format=json", "access-rule", "list")
	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(got), &env); err != nil || !strings.Contains(env.Error.Message, "invalid syntax") {
		t.Errorf("got %q, want one JSON error naming the rejected value", got)
	}
}
