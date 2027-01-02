package datumconfig

import (
	"fmt"
	"strings"
	"sync"

	customerrors "go.datum.net/datumctl/internal/errors"
)

// SessionEnvVar names the environment variable that runs one datumctl process
// as a given session. The --session flag takes precedence over it.
const SessionEnvVar = "DATUM_SESSION"

// SessionOverrideAnnotation marks a command that changes the active session or
// its login. Such commands reject --session and ignore DATUM_SESSION, since
// acting "as another session" while changing which session is active is
// contradictory.
const SessionOverrideAnnotation = "datumctl.session-override"

// SessionOverrideRejected is the SessionOverrideAnnotation value for commands
// that reject a session override.
const SessionOverrideRejected = "reject"

// SessionOverrideSource records where a session override came from, so output
// can tell the user why the command is not running as the active session.
type SessionOverrideSource string

const (
	SessionOverrideFromFlag SessionOverrideSource = "--session"
	SessionOverrideFromEnv  SessionOverrideSource = SessionEnvVar
)

// sessionOverride is the process-wide session override. It lives only in
// memory: ActiveSessionEntry and CurrentContextEntry consult it, but it is
// never a field of ConfigV1Beta1, so saving the config can never persist it.
var sessionOverride struct {
	mu      sync.RWMutex
	name    string
	source  SessionOverrideSource
	// context is the context picked in this process (console switcher). The
	// whole entry is kept, not just its name: every request reloads the
	// config from disk, where a context picked under an override is absent.
	context *DiscoveredContext

	// pending holds a DATUM_SESSION value recorded without validating it. A
	// wrong --session value still fails immediately at the command line, but
	// DATUM_SESSION is resolved lazily, on the first call that consults the
	// active session, so a stale export left behind by a previous login only
	// breaks the commands that actually need a session. See
	// ResolvePendingOverride.
	pending string
}

// SetSessionOverride makes every lookup of the active session in this process
// return the named session, without changing the stored active session or
// current context. name must be a session name; resolve user input first with
// ResolveSessionSelector.
func SetSessionOverride(name string, source SessionOverrideSource) {
	sessionOverride.mu.Lock()
	defer sessionOverride.mu.Unlock()
	sessionOverride.name = name
	sessionOverride.source = source
	sessionOverride.context = nil
	sessionOverride.pending = ""
}

// ClearSessionOverride removes the process-wide session override, including
// any unresolved pending DATUM_SESSION value.
func ClearSessionOverride() {
	SetSessionOverride("", "")
}

// SetPendingSessionOverride records a DATUM_SESSION value without validating
// it against the config. Nothing fails until something calls
// ResolvePendingOverride (via ActiveSessionEntryE / CurrentContextEntryE), so
// commands that never consult the active session succeed even when the value
// names no session.
func SetPendingSessionOverride(value string) {
	sessionOverride.mu.Lock()
	defer sessionOverride.mu.Unlock()
	sessionOverride.name = ""
	sessionOverride.source = SessionOverrideFromEnv
	sessionOverride.context = nil
	sessionOverride.pending = value
}

// SessionOverride returns the overriding session name and where it came from,
// or ("", "") when the process runs as the stored active session.
func SessionOverride() (string, SessionOverrideSource) {
	sessionOverride.mu.RLock()
	defer sessionOverride.mu.RUnlock()
	return sessionOverride.name, sessionOverride.source
}

// SuggestCommand returns the datumctl command line for args, for a message
// telling the person what to run next. When this process runs as an overriding
// session, the command names that session, so it doesn't run as the stored
// active one.
//
// Arguments are quoted where a shell needs it, so the result is ready to paste.
// Print it on a line of its own: quotes around it would end at the first quote
// inside it, and leave the rest to the shell.
func SuggestCommand(args ...string) string {
	if name, _ := SessionOverride(); name != "" {
		args = append([]string{"--session", name}, args...)
	}
	return commandLine(args...)
}

// SuggestUseContext returns the command that switches to the organization's
// context. Print it as SuggestCommand says, indented by two spaces. 'ctx use'
// works on the stored active session and rejects --session, so under an
// override the command that switches to that session comes first, on its own
// line: Windows PowerShell 5.1 has no "&&".
func SuggestUseContext(organization string) string {
	use := commandLine("ctx", "use", organization)
	if name, _ := SessionOverride(); name != "" {
		return commandLine("auth", "switch", name) + "\n  " + use
	}
	return use
}

func commandLine(args ...string) string {
	words := []string{"datumctl"}
	for _, arg := range args {
		words = append(words, shellQuote(arg))
	}
	return strings.Join(words, " ")
}

// shellQuote quotes arg for a POSIX shell if it needs it.
func shellQuote(arg string) string {
	if arg == "" || strings.ContainsFunc(arg, needsShellQuote) {
		return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	return arg
}

func needsShellQuote(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return false
	default:
		return !strings.ContainsRune("@._+-:/%", r)
	}
}

// HasSessionOverride reports whether this process runs as an overriding
// session: a validated --session, an already-resolved DATUM_SESSION, or a
// DATUM_SESSION still pending resolution. Callers that only need to know
// whether to skip persisting the active session (console re-login, the
// context switcher) should treat a pending override the same as a resolved
// one, since resolving it later must not change their earlier decision.
func HasSessionOverride() bool {
	sessionOverride.mu.RLock()
	defer sessionOverride.mu.RUnlock()
	return sessionOverride.name != "" || sessionOverride.pending != ""
}

// SetOverrideContext selects a context for the rest of this process while a
// session override is active, in place of writing current-context to disk.
// The context need not be stored in the config: every config loaded in this
// process resolves to it. It is ignored when no override is active, and
// lookups ignore it when it belongs to another session.
func SetOverrideContext(ctx DiscoveredContext) {
	sessionOverride.mu.Lock()
	defer sessionOverride.mu.Unlock()
	if sessionOverride.name != "" || sessionOverride.pending != "" {
		sessionOverride.context = &ctx
	}
}

// overrideContext returns a copy of the context picked in this process, or
// nil.
func overrideContext() *DiscoveredContext {
	sessionOverride.mu.RLock()
	defer sessionOverride.mu.RUnlock()
	if sessionOverride.context == nil {
		return nil
	}
	ctx := *sessionOverride.context
	return &ctx
}

// ActiveSessionName returns the name of the session this process acts as: the
// session override when one is set, else the stored active session.
func (c *ConfigV1Beta1) ActiveSessionName() string {
	if s := c.ActiveSessionEntry(); s != nil {
		return s.Name
	}
	if name, _ := SessionOverride(); name != "" {
		return name
	}
	return c.ActiveSession
}

// CurrentContextName returns the name of the context this process acts in, or
// "" when there is none. Callers comparing against the current context use it
// instead of the stored CurrentContext so a session override is honored.
func (c *ConfigV1Beta1) CurrentContextName() string {
	if ctx := c.CurrentContextEntry(); ctx != nil {
		return ctx.Name
	}
	return ""
}

// overrideContextEntry returns the context for the overriding session: a
// context picked earlier in this process, else the stored current context when
// it belongs to that session, else the session's last-used context, else nil.
func (c *ConfigV1Beta1) overrideContextEntry(sessionName string) *DiscoveredContext {
	if picked := overrideContext(); picked != nil && picked.Session == sessionName {
		if stored := c.ContextByName(picked.Name); stored != nil && stored.Session == sessionName {
			return stored
		}
		return picked
	}
	candidates := []string{c.CurrentContext}
	if s := c.SessionByName(sessionName); s != nil {
		candidates = append(candidates, s.LastContext)
	}
	for _, name := range candidates {
		if name == "" {
			continue
		}
		if ctx := c.ContextByName(name); ctx != nil && ctx.Session == sessionName {
			return ctx
		}
	}
	return nil
}

// ResolveSessionSelector finds the session a --session flag or DATUM_SESSION
// value names: an exact session name (email@api-host), or an email signed in
// on exactly one endpoint. An email signed in on several endpoints, or a value
// matching nothing, returns a UserError listing the valid choices.
func (c *ConfigV1Beta1) ResolveSessionSelector(value string, source SessionOverrideSource) (*Session, error) {
	value = strings.TrimSpace(value)
	if s := c.SessionByName(value); s != nil {
		return s, nil
	}
	matches := c.SessionByEmail(value)
	if len(matches) == 1 {
		return matches[0], nil
	}

	if len(matches) > 1 {
		var b strings.Builder
		b.WriteString("Name the session instead:")
		for _, s := range matches {
			fmt.Fprintf(&b, "\n  --session %s", s.Name)
		}
		return nil, customerrors.NewUserErrorWithHint(
			fmt.Sprintf("%s is signed in on more than one endpoint, so %s %s is ambiguous.", value, source, value),
			b.String(),
		)
	}

	if len(c.Sessions) == 0 {
		return nil, customerrors.NewUserErrorWithHint(
			fmt.Sprintf("No session matches %s %s: no accounts are signed in.", source, value),
			"Run 'datumctl login' to authenticate.",
		)
	}
	var b strings.Builder
	b.WriteString("Valid sessions:")
	for _, s := range c.Sessions {
		fmt.Fprintf(&b, "\n  %s", s.Name)
	}
	b.WriteString("\nPass a session name, or an email signed in on one endpoint. Run 'datumctl auth list' to see accounts.")
	return nil, customerrors.NewUserErrorWithHint(
		fmt.Sprintf("No session matches %s %s.", source, value),
		b.String(),
	)
}

// resolvePendingOverride validates a DATUM_SESSION recorded via
// SetPendingSessionOverride against cfg, the first time something needs the
// active session. On success it caches the resolved session name so later
// calls in this process skip re-resolving. On failure it returns the same
// clear UserError ResolveSessionSelector would give a bad --session, so a
// stale DATUM_SESSION never reads back as "not logged in" — it fails loudly
// for whatever command needed a session.
//
// A no-op when there is nothing pending: no override, or one already
// resolved (from --session or an earlier call here).
func resolvePendingOverride(cfg *ConfigV1Beta1) error {
	sessionOverride.mu.RLock()
	name := sessionOverride.name
	pending := sessionOverride.pending
	source := sessionOverride.source
	sessionOverride.mu.RUnlock()

	if name != "" || pending == "" {
		return nil
	}

	s, err := cfg.ResolveSessionSelector(pending, source)
	if err != nil {
		return err
	}
	// Keep a context picked while the override was pending.
	sessionOverride.mu.Lock()
	defer sessionOverride.mu.Unlock()
	if sessionOverride.name == "" && sessionOverride.pending == pending {
		sessionOverride.name = s.Name
		sessionOverride.pending = ""
	}
	return nil
}

// ActiveSessionEntryE is the error-returning counterpart of ActiveSessionEntry.
// It resolves a pending DATUM_SESSION override first, so a stale value
// surfaces as a UserError instead of silently falling back to the stored
// active session. Callers that need a session (the REST config factory,
// GetUserKeyForCurrentSession, whoami, plugin env injection) should call this
// instead of ActiveSessionEntry.
func (c *ConfigV1Beta1) ActiveSessionEntryE() (*Session, error) {
	if err := resolvePendingOverride(c); err != nil {
		return nil, err
	}
	return c.ActiveSessionEntry(), nil
}

// CurrentContextEntryE is the error-returning counterpart of
// CurrentContextEntry, resolving a pending DATUM_SESSION override first. See
// ActiveSessionEntryE.
func (c *ConfigV1Beta1) CurrentContextEntryE() (*DiscoveredContext, error) {
	if err := resolvePendingOverride(c); err != nil {
		return nil, err
	}
	return c.CurrentContextEntry(), nil
}

// ApplySessionOverride resolves value against the config at the default path
// and, when it names a session, installs it as the process-wide override. An
// empty value clears any override. It returns the selected session.
func ApplySessionOverride(value string, source SessionOverrideSource) (*Session, error) {
	if strings.TrimSpace(value) == "" {
		ClearSessionOverride()
		return nil, nil
	}
	cfg, err := LoadAuto()
	if err != nil {
		return nil, err
	}
	s, err := cfg.ResolveSessionSelector(value, source)
	if err != nil {
		return nil, err
	}
	SetSessionOverride(s.Name, source)
	return s, nil
}
