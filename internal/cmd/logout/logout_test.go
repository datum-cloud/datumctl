package logout

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"go.datum.net/datumctl/internal/authutil"
	"go.datum.net/datumctl/internal/datumconfig"
	"go.datum.net/datumctl/internal/keyring"
)

const (
	saEmail   = "ci-bot@proj.iam.datum.net"
	saKey     = "ci-bot@auth.datum.net"
	saEmail2  = "deploy-bot@proj.iam.datum.net"
	saKey2    = "deploy-bot@auth.datum.net"
	userEmail = "person@example.com"
	userKey   = "person@auth.datum.net"
)

// setupLogoutEnv points HOME and XDG_CONFIG_HOME at a temp dir, mocks the
// keyring, and writes a config holding the given sessions.
func setupLogoutEnv(t *testing.T, sessions ...datumconfig.Session) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	keyring.MockInit()

	cfg := datumconfig.NewV1Beta1()
	cfg.Sessions = sessions
	if err := datumconfig.SaveV1Beta1(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
}

func session(email, userKey string) datumconfig.Session {
	return datumconfig.Session{
		Name:      datumconfig.SessionName(email, "api.datum.net"),
		UserKey:   userKey,
		UserEmail: email,
		Endpoint:  datumconfig.Endpoint{Server: "https://api.datum.net"},
	}
}

// writeKeyFile writes a service-account key file for userKey and returns its path.
func writeKeyFile(t *testing.T, userKey string) string {
	t.Helper()
	path, err := authutil.WriteServiceAccountKeyFile(userKey, "-----BEGIN PRIVATE KEY-----\nfake\n-----END PRIVATE KEY-----\n")
	if err != nil {
		t.Fatalf("write key file: %v", err)
	}
	return path
}

func assertNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("key file %s still exists after logout (stat err: %v)", path, err)
	}
}

func runLogout(t *testing.T, args ...string) error {
	t.Helper()
	cmd := Command()
	cmd.SetArgs(args)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	return cmd.Execute()
}

func TestLogoutByEmailRemovesServiceAccountKeyFile(t *testing.T) {
	setupLogoutEnv(t, session(saEmail, saKey), session(saEmail2, saKey2))
	path := writeKeyFile(t, saKey)
	otherPath := writeKeyFile(t, saKey2)

	if err := runLogout(t, saEmail); err != nil {
		t.Fatalf("logout: %v", err)
	}

	assertNoFile(t, path)
	if _, err := os.Stat(otherPath); err != nil {
		t.Errorf("logout of %s removed another account's key file: %v", saEmail, err)
	}
}

func TestLogoutAllRemovesEveryServiceAccountKeyFile(t *testing.T) {
	setupLogoutEnv(t, session(saEmail, saKey), session(saEmail2, saKey2), session(userEmail, userKey))
	path := writeKeyFile(t, saKey)
	path2 := writeKeyFile(t, saKey2)

	if err := runLogout(t, "--all"); err != nil {
		t.Fatalf("logout --all: %v", err)
	}

	assertNoFile(t, path)
	assertNoFile(t, path2)
}

func TestLogoutSessionWithoutKeyFileSucceeds(t *testing.T) {
	setupLogoutEnv(t, session(userEmail, userKey))

	if err := runLogout(t, userEmail); err != nil {
		t.Fatalf("logout of a session with no key file: %v", err)
	}

	cfg, err := datumconfig.LoadAuto()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if len(cfg.Sessions) != 0 {
		t.Errorf("sessions after logout = %d, want 0", len(cfg.Sessions))
	}
}
