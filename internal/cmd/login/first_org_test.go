package login

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"go.datum.net/datumctl/internal/orgsetup"
)

type fakeFirstOrgAPI struct {
	accountErr error
	invs       []orgsetup.Invitation
	askedFor   string
}

func (f *fakeFirstOrgAPI) WaitForAccount(context.Context, io.Writer, time.Duration, time.Duration) (orgsetup.Account, error) {
	return orgsetup.Account{State: orgsetup.AccountApproved, Email: "alex@acme.example"}, f.accountErr
}

func (f *fakeFirstOrgAPI) Invitations(_ context.Context, email string, _ time.Time) ([]orgsetup.Invitation, error) {
	f.askedFor = email
	return f.invs, nil
}

func TestGuideFirstOrganization(t *testing.T) {
	t.Run("no invitations", func(t *testing.T) {
		var out, errOut bytes.Buffer
		api := &fakeFirstOrgAPI{}
		if err := guideFirstOrganization(t.Context(), &out, &errOut, api, "token@acme.example", "api.staging.env.datum.net"); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		for _, want := range []string{"don't have an organization yet", "Create one:", "datumctl create organization", "https://cloud.staging.env.datum.net"} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in:\n%s", want, got)
			}
		}
		if api.askedFor != "alex@acme.example" {
			t.Errorf("listed invitations for %q, want the account's email", api.askedFor)
		}
	})

	t.Run("lists invitations first", func(t *testing.T) {
		var out bytes.Buffer
		api := &fakeFirstOrgAPI{invs: []orgsetup.Invitation{{Organization: "org-b", OrganizationName: "Team B", InvitedBy: "Sam"}}}
		if err := guideFirstOrganization(t.Context(), &out, io.Discard, api, "", "api.datum.net"); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if !strings.Contains(got, "You can join:\n  Team B (org-b): Sam invited you") ||
			strings.Index(got, "invitations accept") > strings.Index(got, "datumctl create organization") {
			t.Errorf("out:\n%s", got)
		}
	})

	t.Run("account held", func(t *testing.T) {
		api := &fakeFirstOrgAPI{accountErr: errors.New("Your account is under review.")}
		if err := guideFirstOrganization(t.Context(), io.Discard, io.Discard, api, "", "api.datum.net"); err == nil {
			t.Fatal("expected the account error")
		}
	})
}
