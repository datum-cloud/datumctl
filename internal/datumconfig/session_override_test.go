package datumconfig

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	soProd    = "swells@datum.net@api.datum.net"
	soStaging = "swells@datum.net@api.staging.env.datum.net"
	soSolo    = "solo@example.com@api.datum.net"
)

var (
	soProdCtx     = QualifiedContextName(soProd, "org-prod")
	soStagingCtx  = QualifiedContextName(soStaging, "org-staging")
	soStagingProj = QualifiedContextName(soStaging, "org-staging/proj")
	// soStagingNew is a context the config does not store.
	soStagingNew = QualifiedContextName(soStaging, "org-new")
)

func overrideTestConfig() *ConfigV1Beta1 {
	cfg := NewV1Beta1()
	cfg.Sessions = []Session{
		{Name: soProd, UserEmail: "swells@datum.net", LastContext: soProdCtx},
		{Name: soStaging, UserEmail: "swells@datum.net", LastContext: soStagingCtx},
		{Name: soSolo, UserEmail: "solo@example.com"},
	}
	cfg.Contexts = []DiscoveredContext{
		{Name: soProdCtx, Session: soProd, OrganizationID: "org-prod"},
		{Name: soStagingCtx, Session: soStaging, OrganizationID: "org-staging"},
		{Name: soStagingProj, Session: soStaging, OrganizationID: "org-staging", ProjectID: "proj"},
	}
	cfg.ActiveSession = soProd
	cfg.CurrentContext = soProdCtx
	return cfg
}

func TestResolveSessionSelector(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		source  SessionOverrideSource
		want    string
		wantErr []string
	}{
		{name: "exact session name", value: soStaging, want: soStaging},
		{name: "surrounding space is ignored", value: "  " + soStaging + " ", want: soStaging},
		{name: "unique email", value: "solo@example.com", want: soSolo},
		{name: "shared email lists each --session", value: "swells@datum.net", source: SessionOverrideFromFlag,
			wantErr: []string{"--session swells@datum.net is ambiguous", "--session " + soProd, "--session " + soStaging}},
		{name: "unknown value lists every session", value: "nobody@example.com", source: SessionOverrideFromEnv,
			wantErr: []string{"No session matches DATUM_SESSION nobody@example.com.", soProd, soStaging, soSolo}},
		{name: "email suffix is not a match", value: "datum.net", source: SessionOverrideFromFlag,
			wantErr: []string{"No session matches --session datum.net."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := overrideTestConfig().ResolveSessionSelector(tt.value, tt.source)
			if len(tt.wantErr) > 0 {
				if err == nil {
					t.Fatalf("expected an error, got session %q", s.Name)
				}
				for _, w := range tt.wantErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error missing %q:\n%s", w, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if s.Name != tt.want {
				t.Errorf("session = %q, want %q", s.Name, tt.want)
			}
		})
	}

	_, err := NewV1Beta1().ResolveSessionSelector("x", SessionOverrideFromFlag)
	if err == nil || !strings.Contains(err.Error(), "datumctl login") {
		t.Errorf("no sessions: err = %v, want a hint to log in", err)
	}
}

func TestSessionOverrideLookups(t *testing.T) {
	tests := []struct {
		name        string
		override    string
		current     string // stored current-context, when not the default
		pick        string // SetOverrideContext
		wantSession string
		wantContext string
	}{
		{name: "no override", wantSession: soProd, wantContext: soProdCtx},
		{name: "override uses its last context", override: soStaging, wantSession: soStaging, wantContext: soStagingCtx},
		{name: "override without a context has none", override: soSolo, wantSession: soSolo, wantContext: ""},
		{name: "override matching the active session keeps the current context",
			override: soStaging, current: soStagingProj, wantSession: soStaging, wantContext: soStagingProj},
		{name: "context picked in this process wins",
			override: soStaging, pick: soStagingProj, wantSession: soStaging, wantContext: soStagingProj},
		{name: "context picked from another session is ignored",
			override: soStaging, pick: soProdCtx, wantSession: soStaging, wantContext: soStagingCtx},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(ClearSessionOverride)
			cfg := overrideTestConfig()
			if tt.current != "" {
				cfg.CurrentContext = tt.current
			}
			if tt.override != "" {
				SetSessionOverride(tt.override, SessionOverrideFromFlag)
			}
			if tt.pick != "" {
				SetOverrideContext(*cfg.ContextByName(tt.pick))
			}
			if got := cfg.ActiveSessionEntry(); got == nil || got.Name != tt.wantSession {
				t.Errorf("ActiveSessionEntry = %v, want %q", got, tt.wantSession)
			}
			if got := cfg.ActiveSessionName(); got != tt.wantSession {
				t.Errorf("ActiveSessionName = %q, want %q", got, tt.wantSession)
			}
			if got := cfg.CurrentContextName(); got != tt.wantContext {
				t.Errorf("CurrentContextName = %q, want %q", got, tt.wantContext)
			}
		})
	}
}

// Saving a config while an override is active writes the stored active
// session and current context, never the override.
func TestSessionOverrideIsNeverSaved(t *testing.T) {
	t.Cleanup(ClearSessionOverride)
	path := filepath.Join(t.TempDir(), "config")
	cfg := overrideTestConfig()
	if err := SaveV1Beta1ToPath(cfg, path); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)

	SetSessionOverride(soStaging, SessionOverrideFromEnv)
	// A context picked in this process is held in memory only, as the console
	// switcher does; saving must not write it.
	SetOverrideContext(DiscoveredContext{Name: soStagingNew, Session: soStaging, OrganizationID: "org-new"})
	loaded, err := LoadV1Beta1FromPath(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.CurrentContextName() != soStagingNew {
		t.Fatalf("override not in effect")
	}
	if err := SaveV1Beta1ToPath(loaded, path); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Errorf("config changed by saving under an override:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// A context picked under an override is found by every config loaded in this
// process, not only the one the picker changed. The REST config factory
// reloads the config from disk for each request, and the picked context is
// not stored there.
func TestOverrideContextNotInConfig(t *testing.T) {
	picked := DiscoveredContext{Name: soStagingNew, Session: soStaging, OrganizationID: "org-new"}
	tests := []struct {
		name     string
		override func()
	}{
		{"--session", func() { SetSessionOverride(soStaging, SessionOverrideFromFlag) }},
		// Picked before anything resolved DATUM_SESSION; resolving it must
		// not drop the pick.
		{"pending DATUM_SESSION", func() { SetPendingSessionOverride(soStaging) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(ClearSessionOverride)
			path := filepath.Join(t.TempDir(), "config")
			if err := SaveV1Beta1ToPath(overrideTestConfig(), path); err != nil {
				t.Fatal(err)
			}
			tt.override()
			SetOverrideContext(picked)

			fresh, err := LoadV1Beta1FromPath(path)
			if err != nil {
				t.Fatal(err)
			}
			got, err := fresh.CurrentContextEntryE()
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || got.Name != soStagingNew || got.OrganizationID != "org-new" {
				t.Errorf("CurrentContextEntryE = %+v, want %q", got, soStagingNew)
			}
			if s := fresh.ActiveSessionEntry(); s == nil || s.Name != soStaging {
				t.Errorf("ActiveSessionEntry = %v, want %q", s, soStaging)
			}
		})
	}
}

// Without an override a pick is ignored, so it cannot leak into later lookups.
func TestOverrideContextNeedsOverride(t *testing.T) {
	t.Cleanup(ClearSessionOverride)
	ClearSessionOverride()
	SetOverrideContext(DiscoveredContext{Name: soStagingNew, Session: soStaging, OrganizationID: "org-new"})
	if got := overrideContext(); got != nil {
		t.Errorf("overrideContext = %+v, want nil without an override", got)
	}
}

func TestSuggestCommand(t *testing.T) {
	t.Cleanup(ClearSessionOverride)
	for _, tt := range []struct {
		session      string
		source       SessionOverrideSource
		organization string
		want, wantIn string // want is SuggestCommand's result, wantIn SuggestUseContext's
	}{
		{"", "", "org-abc12", "datumctl get organizations org-abc12", "datumctl ctx use org-abc12"},
		{"", "", "my org", "datumctl get organizations 'my org'", "datumctl ctx use 'my org'"},
		{"alex+ci@acme.example@api.datum.net", SessionOverrideFromFlag, "org-abc12",
			"datumctl --session alex+ci@acme.example@api.datum.net get organizations org-abc12",
			"datumctl auth switch alex+ci@acme.example@api.datum.net\n  datumctl ctx use org-abc12"},
		{"alex@acme.example@api.datum.net", SessionOverrideFromEnv, "org-abc12",
			"datumctl --session alex@acme.example@api.datum.net get organizations org-abc12",
			"datumctl auth switch alex@acme.example@api.datum.net\n  datumctl ctx use org-abc12"},
		{"o'neil@acme.example", SessionOverrideFromFlag, "org-abc12",
			`datumctl --session 'o'\''neil@acme.example' get organizations org-abc12`,
			"datumctl auth switch 'o'\\''neil@acme.example'\n  datumctl ctx use org-abc12"},
	} {
		SetSessionOverride(tt.session, tt.source)
		if got := SuggestCommand("get", "organizations", tt.organization); got != tt.want {
			t.Errorf("session %q:\n got %s\nwant %s", tt.session, got, tt.want)
		}
		if got := SuggestUseContext(tt.organization); got != tt.wantIn {
			t.Errorf("session %q:\n got %s\nwant %s", tt.session, got, tt.wantIn)
		}
	}
}

// TestSuggestedCommandsInShell pastes the commands into a real shell, where
// datumctl prints each argument it gets.
func TestSuggestedCommandsInShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh to run the commands in")
	}
	t.Cleanup(ClearSessionOverride)
	run := func(command string) string {
		t.Helper()
		out, err := exec.Command(sh, "-c", "datumctl() { printf '[%s]' \"$@\"; echo; }\n"+command).CombinedOutput()
		if err != nil {
			t.Errorf("%s: %v\n%s", command, err, out)
		}
		return string(out)
	}
	for _, arg := range []string{
		"alex@acme.example@api.datum.net", "o'neil@acme.example", "two words", "$(echo injected)", "`echo injected`",
		"a; echo injected", "a && echo injected", "$HOME", "~", "*", "a\nb", `back\slash`, `"quoted"`, "#comment", "''",
	} {
		SetSessionOverride(arg, SessionOverrideFromFlag)
		if got, want := run(SuggestCommand("get", "organizations", arg)), "[--session]["+arg+"][get][organizations]["+arg+"]\n"; got != want {
			t.Errorf("SuggestCommand with %q:\n got %s\nwant %s", arg, got, want)
		}
		if got, want := run(SuggestUseContext(arg)), "[auth][switch]["+arg+"]\n[ctx][use]["+arg+"]\n"; got != want {
			t.Errorf("SuggestUseContext with %q:\n got %s\nwant %s", arg, got, want)
		}
	}
	ClearSessionOverride()
	if got, want := run(SuggestCommand("get", "organizations", "")), "[get][organizations][]\n"; got != want {
		t.Errorf("empty argument: got %s, want %s", got, want)
	}
}
