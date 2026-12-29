package plugindispatch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"go.datum.net/datumctl/internal/client"
	"go.datum.net/datumctl/internal/datumconfig"
	customerrors "go.datum.net/datumctl/internal/errors"
	"go.datum.net/datumctl/internal/pluginstore"
)

// ForwardPlugin checks whether os.Args represents a plugin invocation and, if so,
// replaces the current process with the plugin binary before cobra can parse (and
// discard) flags that belong to the plugin's own subcommands. This verbatim
// forwarding is what lets "datumctl <plugin> <subcmd> -o wide" work without the
// caller having to insert a "--" separator.
//
// It execs both managed plugins (found in pluginsDir, gated by a SHA256 integrity
// check) and trusted PATH plugins (milo-<name>/datumctl-<name>, gated by the same
// pluginstore.IsTrusted check the help/completion forward paths and the root RunE
// use). An untrusted or unknown PATH binary is left for cobra, where the root RunE
// surfaces the "has not been trusted" guidance — it is never exec'd or handed
// DATUM_* credentials from here.
//
// Must be called after the cobra command tree is fully built so that IsBuiltIn
// can correctly distinguish plugin names from registered subcommands.
// On success this function does not return (process is replaced).
//
// The global --session flag, wherever the user put it on the command line, or
// the DATUM_SESSION environment variable runs the plugin as that session. When
// the session cannot be resolved, ForwardPlugin returns the UserError so the
// caller can report it; the plugin is not run.
//
// datumctl's other global flags are accepted in front of the plugin name
// ("datumctl --project P compute logs W -c zitadel") and applied to the
// factory before the plugin's environment is built, so the plugin sees the
// requested scope and never sees the flags themselves. Flags after the plugin
// name are the plugin's and are forwarded untouched, as they always were.
func ForwardPlugin(pluginsDir string, root *cobra.Command, factory *client.DatumCloudFactory) error {
	sessionValue, args, hasSessionFlag := splitSessionFlag(os.Args[1:])
	globals := globalFlags(root)
	globalValues, args, err := splitGlobalFlags(globals, args)
	if err != nil || len(args) == 0 {
		// An unknown or malformed global flag, --help, or a line with no
		// command on it: cobra parses it and reports the problem.
		return nil
	}
	name := args[0]
	pluginArgs := args[1:]
	route, routedArgs, routedValues, routed := resolveRoute(globals, args)
	if routed {
		name, pluginArgs = route.plugin, routedArgs
		globalValues = append(globalValues, routedValues...)
	}

	if IsBuiltIn(root, name) {
		return nil
	}
	// Resolve here, not only in the root RunE: forwarding happens before cobra
	// parses, so this is the path that carries the plugin's own flags through
	// under the old command name.
	aliasedFrom := ""
	if plugin, aliased := ResolveLegacyAlias(name); aliased {
		aliasedFrom, name = name, plugin
	}

	var binaryPath string
	var managed bool
	if routed {
		if binaryPath, err = routedPluginPath(pluginsDir, route); err != nil {
			applyErrorFormat(globals, globalValues)
			return err
		}
		managed = true
	} else if binaryPath, managed, err = FindPlugin(name, pluginsDir); err != nil {
		// Not a known plugin in the managed dir or on PATH — let cobra handle it.
		return nil
	}
	if aliasedFrom != "" {
		NoticeLegacyAlias(os.Stderr, aliasedFrom, name)
	}

	if managed {
		// Verify the on-disk binary's SHA256 matches the recorded manifest entry.
		// This guards against the binary being silently replaced after install.
		if verifyErr := VerifyManagedPluginIntegrity(pluginsDir, name, binaryPath); verifyErr != nil {
			if routed {
				applyErrorFormat(globals, globalValues)
				return routeFailure(route, verifyErr)
			}
			return verifyErr
		}
	} else {
		// Unmanaged PATH plugin. Trust must be established BEFORE exec because Exec
		// injects DATUM_CREDENTIALS_HELPER; an untrusted binary must never reach it.
		// Resolve symlinks once so the trust check and the subsequent exec act on
		// the same real path (TOCTOU defense, matching the root RunE and the
		// help/completion forward paths).
		if abs, absErr := filepath.EvalSymlinks(binaryPath); absErr == nil {
			binaryPath = abs
		}
		if !pluginstore.IsTrusted(pluginsDir, name, binaryPath) {
			// Untrusted/unknown binary: fall through to cobra unchanged. The root
			// RunE surfaces the "has not been trusted" guidance; do not exec or
			// inject credentials here.
			return nil
		}
	}

	// Only now, with the line known to be a trusted plugin invocation, do the
	// leading global flags touch the factory. Doing it earlier would leave
	// --project applied on a line cobra is about to parse again.
	if err := applyGlobalFlags(globals, globalValues); err != nil {
		if routed {
			// After a route matched, falling through to cobra would run the parent's plugin instead.
			applyErrorFormat(globals, globalValues)
			return routeFailure(route, err)
		}
		// A value the flag rejects (say "-v abc"): cobra reports it in its own
		// words, since it parses the same flags next.
		return nil
	}
	if err := root.ValidateFlagGroups(); err != nil {
		// --project with --organization, for example. Falling through would bury
		// this under cobra's "unknown flag" for the plugin's own flags.
		return customerrors.NewUserError(err.Error())
	}

	if err := applyPluginSessionOverride(sessionValue, hasSessionFlag); err != nil {
		if routed {
			return routeFailure(route, err)
		}
		return err
	}

	if err := Exec(binaryPath, pluginArgs, factory); err != nil {
		if routed {
			return routeFailure(route, err)
		}
		return err
	}
	return nil
}

// globalFlags returns datumctl's global flag set: the root command's persistent
// flags plus pflag.CommandLine (which carries the logging flags such as -v),
// merged the same way cobra merges them before it parses.
func globalFlags(root *cobra.Command) *pflag.FlagSet {
	flags := root.PersistentFlags()
	flags.AddFlagSet(pflag.CommandLine)
	return flags
}

// globalFlagValue is one global flag taken off the front of a plugin command
// line, in the order it appeared.
type globalFlagValue struct {
	name, value string
}

// flagRecorder is a pflag.Value that records what a flag was set to instead of
// applying it, so a parse has no effect until the caller decides to apply it.
type flagRecorder struct {
	name string
	into *[]globalFlagValue
}

func (r *flagRecorder) String() string { return "" }
func (r *flagRecorder) Type() string   { return "string" }
func (r *flagRecorder) Set(v string) error {
	*r.into = append(*r.into, globalFlagValue{name: r.name, value: v})
	return nil
}

// splitGlobalFlags takes datumctl's own global flags off the front of a plugin
// command line and returns them with the rest of the line, which starts with
// the plugin name: "--project P compute logs W -c zitadel" gives [{project P}]
// and ["compute", "logs", "W", "-c", "zitadel"].
//
// Parsing stops at the first positional argument, so the plugin's own flags —
// which may reuse datumctl's names and shorthands — are never touched, and a
// bare "--" ends datumctl's flags as it does for cobra. Both "--flag value" and
// "--flag=value" are accepted. globals supplies the definitions, in particular
// which flags take a value, which is what tells "--platform-wide compute" apart
// from "--project compute".
//
// Nothing is applied here: the recorded values are replayed by applyGlobalFlags
// once the line is known to be a plugin invocation, so a built-in command or an
// unknown plugin falls through to cobra with the factory untouched. An unknown
// flag, a flag missing its value, or --help is returned as an error for the
// caller to leave to cobra.
func splitGlobalFlags(globals *pflag.FlagSet, args []string) (values []globalFlagValue, rest []string, err error) {
	scratch := pflag.NewFlagSet("datumctl", pflag.ContinueOnError)
	scratch.SetOutput(io.Discard)
	scratch.SetInterspersed(false)
	globals.VisitAll(func(f *pflag.Flag) {
		scratch.AddFlag(&pflag.Flag{
			Name:        f.Name,
			Shorthand:   f.Shorthand,
			NoOptDefVal: f.NoOptDefVal,
			Value:       &flagRecorder{name: f.Name, into: &values},
		})
	})
	if err := scratch.Parse(args); err != nil {
		return nil, nil, err
	}
	return values, scratch.Args(), nil
}

// applyGlobalFlags sets the recorded global flags on datumctl's own flag set,
// in command-line order, so --project, --organization and --platform-wide reach
// the factory's ConfigFlags before BuildEnv resolves DATUM_PROJECT and
// DATUM_ORG for the plugin.
func applyGlobalFlags(globals *pflag.FlagSet, values []globalFlagValue) error {
	for _, v := range values {
		if err := globals.Set(v.name, v.value); err != nil {
			return err
		}
	}
	return nil
}

// applyErrorFormat sets only --error-format from the recorded global flags, so a route refused before the others are
// applied is still reported in the format the user asked for. The rest stay unapplied, since nothing runs after a
// refusal.
func applyErrorFormat(globals *pflag.FlagSet, values []globalFlagValue) {
	for _, v := range values {
		if v.name == "error-format" {
			_ = globals.Set(v.name, v.value)
		}
	}
}

// splitSessionFlag removes datumctl's global --session flag ("--session X" or
// "--session=X") from a plugin command line and returns the last value given,
// the remaining arguments, and whether the flag was present.
//
// The flag is taken from anywhere in the command line, not just before the
// plugin name: --session belongs to datumctl, and plugins do not define it, so
// leaving one in place makes the plugin refuse the whole command with its own
// "unknown flag: --session".
//
// Everything after a bare "--" is the plugin's to interpret and is left alone.
func splitSessionFlag(args []string) (value string, rest []string, found bool) {
	rest = make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--":
			return value, append(rest, args[i:]...), found
		case args[i] == "--session":
			found = true
			if i+1 < len(args) {
				value = args[i+1]
				i++
			}
		case strings.HasPrefix(args[i], "--session="):
			value, found = strings.TrimPrefix(args[i], "--session="), true
		default:
			rest = append(rest, args[i])
		}
	}
	return value, rest, found
}

// applyPluginSessionOverride installs the session a plugin runs as: the
// --session flag when given, else DATUM_SESSION. BuildEnv then reports that
// session's name and API host to the plugin.
//
// --session is validated immediately, same as the root command. DATUM_SESSION
// is only recorded here; it is resolved lazily by GetUserKeyForCurrentSession
// inside BuildEnv, so a plugin that never needs the session (or a stale value
// left over from a previous logout) does not stop the plugin from running —
// BuildEnv exports an empty DATUM_SESSION/DATUM_API_HOST/DATUM_ORG rather than
// the unrelated real active session.
func applyPluginSessionOverride(flagValue string, hasFlag bool) error {
	if hasFlag {
		// --session with nothing after it would otherwise clear the override and
		// quietly run as the active session, which is the mistake the flag exists
		// to prevent.
		if strings.TrimSpace(flagValue) == "" {
			return customerrors.NewUserErrorWithHint(
				"--session needs a session name.",
				"Run 'datumctl auth list' to see the available session names.",
			)
		}
		_, err := datumconfig.ApplySessionOverride(flagValue, datumconfig.SessionOverrideFromFlag)
		return err
	}
	if v := os.Getenv(datumconfig.SessionEnvVar); v != "" {
		datumconfig.SetPendingSessionOverride(v)
	}
	return nil
}

// VerifyManagedPluginIntegrity loads plugins.json, finds the entry for name,
// hashes the binary at binaryPath, and compares against InstalledPlugin.SHA256.
//
// It fails closed: a managed binary stored under its GENERIC name (e.g. "ipam")
// is trusted only when plugins.json has a record for it with a non-empty SHA256
// that matches the on-disk bytes. A generic-named binary with no record, an
// empty recorded hash, or an unreadable manifest is REJECTED, so a bare binary
// dropped into the managed directory cannot be exec'd with DATUM_* credentials.
//
// The one documented exception is the legacy "datumctl-<name>" layout: plugins
// installed under the datumctl- prefix before install records existed predate
// the SHA256 bookkeeping, so they are allowed through without a record. A
// recorded legacy binary is still hash-checked when an entry is present.
func VerifyManagedPluginIntegrity(pluginsDir, name, binaryPath string) error {
	legacy := isLegacyManagedName(name, binaryPath)

	manifest, err := pluginstore.Load(pluginsDir)
	if err != nil {
		// Manifest unreadable. Legacy datumctl-<name> installs predate records
		// and must still run; generic-named binaries fail closed.
		if legacy {
			return nil
		}
		return fmt.Errorf("plugin %s has no verifiable install record (cannot read plugins.json); run 'datumctl plugin install %s' to (re)install it", name, name)
	}

	entry, ok := manifest.Plugins[name]
	if !ok || entry == nil || entry.SHA256 == "" {
		// No recorded SHA256.
		if legacy {
			return nil
		}
		return fmt.Errorf("plugin %s is not a recorded managed plugin; run 'datumctl plugin install %s' to install it", name, name)
	}

	data, err := os.ReadFile(binaryPath)
	if err != nil {
		return fmt.Errorf("read plugin binary for verification: %w", err)
	}

	sum := sha256.Sum256(data)
	gotHex := hex.EncodeToString(sum[:])

	if !strings.EqualFold(gotHex, entry.SHA256) {
		return fmt.Errorf("plugin %s binary has been modified since install; run 'datumctl plugin install %s' to reinstall", name, name)
	}
	return nil
}

// isLegacyManagedName reports whether binaryPath is the legacy
// "datumctl-<name>" managed layout (with an optional .exe suffix on Windows)
// for the given generic plugin name. Legacy installs predate install records
// and are allowed through VerifyManagedPluginIntegrity without a recorded hash.
func isLegacyManagedName(name, binaryPath string) bool {
	base := filepath.Base(binaryPath)
	if base == "datumctl-"+name {
		return true
	}
	if runtime.GOOS == "windows" && base == "datumctl-"+name+".exe" {
		return true
	}
	return false
}

// ForwardCompletion checks whether os.Args represents a __complete call for a plugin.
// If the second argument is "__complete" and the third argument resolves to a known
// plugin name (managed dir or PATH), it runs the plugin with the completion args and
// exits with the child's exit code.
//
// factory is optional; when non-nil the DATUM_* environment variables are injected
// into the plugin process so that completion handlers can authenticate API calls.
// If factory is nil or BuildEnv fails, the plugin is still executed without env
// injection (completion may return empty candidates rather than failing outright).
//
// Returns nil if not applicable (not a completion call, or name is not a plugin).
// Must be called before cobra.Execute() and after root's persistent flags are
// registered: global flags typed before the plugin name ("datumctl --project P
// compute lo<TAB>") are recognized from root and applied to the factory so the
// plugin completes against the requested scope.
func ForwardCompletion(pluginsDir string, root *cobra.Command, factory *client.DatumCloudFactory) error {
	// Need at least: datumctl __complete <name> [args...]
	if len(os.Args) < 3 {
		return nil
	}
	if os.Args[1] != "__complete" {
		return nil
	}

	// Take --session and the leading global flags out of the completion request
	// the same way the run path does, so they never reach the plugin as
	// arguments it does not know.
	sessionValue, completionArgs, hasSessionFlag := splitSessionFlag(os.Args[2:])
	globals := globalFlags(root)
	globalValues, completionArgs, err := splitGlobalFlags(globals, completionArgs)
	if err != nil || len(completionArgs) == 0 {
		// A partial or malformed global flag is what is being completed; cobra
		// completes datumctl's own flags.
		return nil
	}
	name := completionArgs[0]
	rest := completionArgs[1:]
	route, routedArgs, routedValues, routed := resolveRoute(globals, completionArgs)

	// Find the plugin binary.
	var binaryPath string
	var managed bool
	if routed {
		name, rest = route.plugin, routedArgs
		globalValues = append(globalValues, routedValues...)
		if binaryPath, err = routedPluginPath(pluginsDir, route); err != nil {
			return nil
		}
		managed = true
	} else if binaryPath, managed, err = FindPlugin(name, pluginsDir); err != nil {
		// Not a plugin — let Cobra handle it.
		return nil
	}
	// Completing the word after a parent with routed commands adds them to the parent plugin's candidates.
	addRoutes := !routed && isRouteParent(name) && len(rest) == 1

	// For PATH-based (unmanaged) plugins, verify trust before forwarding
	// completion. Without this check, any datumctl-* binary on PATH would
	// receive DATUM_CREDENTIALS_HELPER on every shell tab-press.
	if !managed {
		// Resolve symlinks so path comparison in IsTrusted is stable.
		if abs, absErr := filepath.EvalSymlinks(binaryPath); absErr == nil {
			binaryPath = abs
		}
		if !pluginstore.IsTrusted(pluginsDir, name, binaryPath) {
			// Silently decline — do not inject credentials or exec the binary.
			// Return nil so cobra can handle completion for built-in commands.
			return nil
		}
	} else if VerifyManagedPluginIntegrity(pluginsDir, name, binaryPath) != nil {
		// Defense in depth: a managed plugin is exec'd with DATUM_* credentials
		// during completion. Fail closed for a bare unrecorded binary dropped
		// into the managed dir so it cannot harvest credentials on a tab-press.
		// Silently decline so cobra still handles built-in completion.
		return nil
	}

	// Strip the plugin name from the forwarded args so the plugin sees
	// ["__complete", <subargs...>] rather than ["__complete", "compute", <subargs...>].
	// The plugin's own cobra tree has no knowledge of its name as a subcommand.
	pluginArgs := append([]string{"__complete"}, rest...)

	cmd := exec.Command(binaryPath, pluginArgs...)
	cmd.Stdin = os.Stdin
	var captured bytes.Buffer
	cmd.Stdout = os.Stdout
	if addRoutes {
		cmd.Stdout = &captured
	}
	cmd.Stderr = os.Stderr

	// Inject DATUM_* variables so the plugin can authenticate API calls during
	// completion. Non-fatal: if env construction fails we proceed without injection
	// and the plugin will return empty candidates instead of erroring.
	if factory != nil {
		// Honor the leading global flags and --session/DATUM_SESSION so
		// completion lists what the plugin will act on. An unusable value is
		// ignored here; running the plugin reports it.
		_ = applyGlobalFlags(globals, globalValues)
		_ = applyPluginSessionOverride(sessionValue, hasSessionFlag)
		if env, buildErr := BuildEnv(factory); buildErr == nil {
			cmd.Env = overlayEnv(os.Environ(), env)
		}
	}

	runErr := cmd.Run()
	if addRoutes {
		_, _ = os.Stdout.Write(withRouteCompletions(captured.Bytes(), name, rest[0]))
	}
	if runErr == nil {
		os.Exit(0)
	}

	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		os.Exit(exitErr.ExitCode())
	}
	// Unexpected error running the plugin — write to stderr before exiting.
	fmt.Fprintf(os.Stderr, "error: plugin %s completion failed: %v\n", name, runErr)
	os.Exit(1)
	return nil // unreachable
}

// ForwardHelp checks whether os.Args looks like "datumctl <plugin-name> ... --help/-h".
// If so, it execs the plugin with the original args (minus the binary name) so the
// plugin's own help is shown instead of datumctl's root help.
//
// Cobra intercepts --help before RunE fires, so this must be called before
// cobra.Execute(), mirroring the ForwardCompletion pattern. It needs root's
// persistent flags registered so that "datumctl --project P <plugin> --help"
// still finds the plugin name behind the global flags.
func ForwardHelp(pluginsDir string, root *cobra.Command) error {
	// Strip "datumctl", any --session, and the leading global flags, so help for
	// "datumctl --project P <plugin> <cmd> --session X --help" reaches the
	// plugin too. The global flags are not applied: help needs no scope.
	_, args, _ := splitSessionFlag(os.Args[1:])
	_, args, err := splitGlobalFlags(globalFlags(root), args)
	if err != nil || len(args) == 0 {
		return nil
	}
	name := args[0]

	// Everything after a bare "--" belongs to the plugin's command (as in
	// splitSessionFlag), so a "-h" there, such as pg_isready's host flag in
	// "datumctl compute exec x -- pg_isready -h host", is not a help request.
	hasHelp := false
	for _, a := range args[1:] {
		if a == "--" {
			break
		}
		if a == "--help" || a == "-h" {
			hasHelp = true
			break
		}
	}
	// A bare parent of routed commands, such as "datumctl iam", is its help: run the plugin's way, it would replace
	// datumctl's process, leaving no way to list the routed commands after it.
	parent := name
	if !hasHelp && (len(args) != 1 || !isRouteParent(name)) {
		return nil
	}
	pluginArgs := args[1:]
	route, routedArgs, _, routed := resolveRoute(globalFlags(root), args)
	aliasedFrom := ""
	if plugin, aliased := ResolveLegacyAlias(name); aliased {
		aliasedFrom, name = name, plugin
	}

	var binaryPath string
	var managed bool
	if routed {
		name, pluginArgs = route.plugin, routedArgs
		if binaryPath, err = routedPluginPath(pluginsDir, route); err != nil {
			// ForwardPlugin reports it, once.
			return nil
		}
		managed = true
	} else if binaryPath, managed, err = FindPlugin(name, pluginsDir); err != nil {
		// Not a known plugin — let Cobra handle it normally.
		return nil
	}
	if !hasHelp && !mayRun(pluginsDir, name, binaryPath, managed) {
		// A bare parent isn't a request for help: ForwardPlugin and the root RunE refuse it in their own words.
		return nil
	}
	if aliasedFrom != "" {
		NoticeLegacyAlias(os.Stderr, aliasedFrom, name)
	}

	// For PATH-based (unmanaged) plugins, verify trust before forwarding help.
	// An unmanaged binary that has not been explicitly trusted must not be exec'd
	// by datumctl under any code path.
	if !managed {
		// Resolve symlinks so path comparison in IsTrusted is stable.
		if abs, absErr := filepath.EvalSymlinks(binaryPath); absErr == nil {
			binaryPath = abs
		}
		if !pluginstore.IsTrusted(pluginsDir, name, binaryPath) {
			return fmt.Errorf("'%s' is an unmanaged plugin that has not been trusted; run: datumctl plugin trust %s", filepath.Base(binaryPath), name)
		}
	}

	// Forward the args to the plugin (strip the plugin name, keep the rest).
	cmd := exec.Command(binaryPath, pluginArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	runErr := cmd.Run()
	if runErr == nil {
		if !routed && isRouteParent(parent) && helpOnly(globalFlags(root), pluginArgs) {
			printRoutes(os.Stdout, pluginsDir, parent)
		}
		os.Exit(0)
	}

	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		os.Exit(exitErr.ExitCode())
	}
	// Unexpected error running the plugin — write to stderr before exiting.
	fmt.Fprintf(os.Stderr, "error: plugin %s --help failed: %v\n", name, runErr)
	os.Exit(1)
	return nil // unreachable
}
