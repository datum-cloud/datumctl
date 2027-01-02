package invitations

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	"go.datum.net/datumctl/internal/datumconfig"
	"go.datum.net/datumctl/internal/orgsetup"
)

type fakeAPI struct {
	invs        []orgsetup.Invitation
	memberships []resourcemanagerv1alpha1.OrganizationMembership
	rolesErr    error
	// account is the account check's state; nil means approved.
	account  *orgsetup.AccountState
	termsErr error
	readErr  error

	calls     []string
	responded []string
	termsFor  []string
}

func init() {
	accountTimeout, accountInterval = 20*time.Millisecond, time.Millisecond
}

func (f *fakeAPI) Account(context.Context) (orgsetup.Account, error) {
	state := orgsetup.AccountApproved
	if f.account != nil {
		state = *f.account
	}
	return orgsetup.Account{State: state, Email: "alex@acme.example"}, nil
}

func (f *fakeAPI) Invitations(_ context.Context, email string, _ time.Time) ([]orgsetup.Invitation, error) {
	if email != "alex@acme.example" {
		return nil, nil
	}
	return f.invs, nil
}

func (f *fakeAPI) RespondToInvitation(_ context.Context, inv orgsetup.Invitation, accept bool) error {
	verb := "decline"
	if accept {
		verb = "accept"
	}
	f.calls = append(f.calls, verb)
	f.responded = append(f.responded, verb+":"+inv.Name)
	return nil
}

func (f *fakeAPI) Memberships(context.Context) ([]resourcemanagerv1alpha1.OrganizationMembership, error) {
	return f.memberships, nil
}

func (f *fakeAPI) WaitForRoles(context.Context, string, time.Duration, time.Duration) error {
	return f.rolesErr
}

func (f *fakeAPI) ReadAgreement(_ context.Context, docs orgsetup.Documents) (orgsetup.Agreement, error) {
	f.calls = append(f.calls, "read")
	return orgsetup.Agreement{Documents: docs}, f.readErr
}

func (f *fakeAPI) NeedsPrivacyAcknowledgement(_ context.Context, _ orgsetup.Agreement, fallback bool) (bool, error) {
	return fallback, nil
}

func (f *fakeAPI) RecordUserTermsAcceptance(context.Context, orgsetup.Agreement) ([]orgsetup.Acceptance, error) {
	f.calls = append(f.calls, "terms")
	f.termsFor = append(f.termsFor, "me")
	return nil, f.termsErr
}

var teamB = orgsetup.Invitation{Name: "inv-1", Namespace: "organization-org-b", Organization: "org-b", OrganizationName: "Team B", InvitedBy: "Sam"}

func newResponder(a *fakeAPI, in string, interactive, acceptTerms bool) (responder, *bytes.Buffer, *bytes.Buffer) {
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	return responder{api: a, in: strings.NewReader(in), out: out, errOut: errOut, interactive: interactive, acceptTerms: acceptTerms}, out, errOut
}

func TestList(t *testing.T) {
	var out bytes.Buffer
	if err := runList(t.Context(), &fakeAPI{invs: []orgsetup.Invitation{teamB}}, &out, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Team B (org-b): Sam invited you") || !strings.Contains(out.String(), "datumctl invitations accept") {
		t.Errorf("out = %q", out.String())
	}

	out.Reset()
	if err := runList(t.Context(), &fakeAPI{}, &out, "json"); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "[]" {
		t.Errorf("json = %q", out.String())
	}
}

func TestAcceptFirstOrganization(t *testing.T) {
	a := &fakeAPI{invs: []orgsetup.Invitation{teamB}}
	r, out, _ := newResponder(a, "", false, true)
	if err := r.accept(t.Context(), "org-b"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(a.calls, ",") != "read,terms,accept" || strings.Join(a.responded, ",") != "accept:inv-1" {
		t.Errorf("calls %v, responded %v", a.calls, a.responded)
	}
	if !strings.Contains(out.String(), "Joined Team B (org-b)") || !strings.Contains(out.String(), "datumctl ctx use org-b") {
		t.Errorf("out = %q", out.String())
	}
}

func TestAcceptWhileAccessIsSetUp(t *testing.T) {
	a := &fakeAPI{invs: []orgsetup.Invitation{teamB}, memberships: []resourcemanagerv1alpha1.OrganizationMembership{{}}, rolesErr: orgsetup.ErrRolesTimeout}
	r, out, _ := newResponder(a, "", false, false)
	if err := r.accept(t.Context(), "org-b"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "still being set up") {
		t.Errorf("out = %q", out.String())
	}
}

func TestDecline(t *testing.T) {
	a := &fakeAPI{invs: []orgsetup.Invitation{teamB}}
	r, out, _ := newResponder(a, "", false, false)
	if err := r.decline(t.Context(), "org-b"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(a.responded, ",") != "decline:inv-1" || !strings.Contains(out.String(), "Declined") {
		t.Errorf("responded %v, out %q", a.responded, out.String())
	}
	if err := r.decline(t.Context(), "org-zzz"); err == nil || !strings.Contains(err.Error(), "no pending invitation") {
		t.Fatalf("err = %v", err)
	}
}

func TestAcceptStopsUnlessAccountApproved(t *testing.T) {
	for _, tt := range []struct {
		name  string
		state orgsetup.AccountState
		want  string
	}{
		{"pending", orgsetup.AccountChecking, "taking longer than usual"},
		{"rejected", orgsetup.AccountUnderReview, "under review"},
		{"suspended", orgsetup.AccountSuspended, "suspended"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			state := tt.state
			// Already a member elsewhere, so the terms don't stop it first.
			a := &fakeAPI{invs: []orgsetup.Invitation{teamB}, memberships: []resourcemanagerv1alpha1.OrganizationMembership{{}}, account: &state}
			r, _, _ := newResponder(a, "", false, true)
			if err := r.accept(t.Context(), "org-b"); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v", err)
			}
			if len(a.termsFor) != 0 || len(a.responded) != 0 {
				t.Fatalf("calls %v: joined or recorded terms for an account that isn't approved", a.calls)
			}
		})
	}
}

func TestAcceptStopsWhenTermsNotRecorded(t *testing.T) {
	a := &fakeAPI{invs: []orgsetup.Invitation{teamB}, termsErr: errors.New("boom")}
	r, _, _ := newResponder(a, "", false, true)
	if err := r.accept(t.Context(), "org-b"); err == nil || !strings.Contains(err.Error(), "Not joined") {
		t.Fatalf("err = %v", err)
	}
	if len(a.responded) != 0 {
		t.Fatal("joined without recording the terms")
	}
}

func TestPrintedCommandsKeepSession(t *testing.T) {
	datumconfig.SetSessionOverride("o'neil; $(id)@acme.example", datumconfig.SessionOverrideFromFlag)
	t.Cleanup(datumconfig.ClearSessionOverride)
	// Each command is on a line of its own, without quotes around it.
	const quoted = `'o'\''neil; $(id)@acme.example'`
	const session = "\n  datumctl --session " + quoted + " "

	var list bytes.Buffer
	if err := runList(t.Context(), &fakeAPI{invs: []orgsetup.Invitation{teamB}}, &list, ""); err != nil {
		t.Fatal(err)
	}
	ready, readyOut, _ := newResponder(&fakeAPI{invs: []orgsetup.Invitation{teamB}}, "", false, true)
	if err := ready.accept(t.Context(), "org-b"); err != nil {
		t.Fatal(err)
	}
	waiting, waitingOut, _ := newResponder(&fakeAPI{invs: []orgsetup.Invitation{teamB}, rolesErr: orgsetup.ErrRolesTimeout}, "", false, true)
	if err := waiting.accept(t.Context(), "org-b"); err != nil {
		t.Fatal(err)
	}
	missing, _, _ := newResponder(&fakeAPI{}, "", false, true)
	notFound := missing.accept(t.Context(), "org-b")
	if notFound == nil {
		t.Fatal("expected an error")
	}

	for _, tt := range []struct{ got, want string }{
		{list.String(), session + "invitations accept ORGANIZATION\n"},
		{list.String(), session + "invitations decline ORGANIZATION\n"},
		{readyOut.String(), "\n  datumctl auth switch " + quoted + "\n  datumctl ctx use org-b\n"},
		{waitingOut.String(), session + "get organizations org-b\n"},
		{notFound.Error() + "\n", session + "invitations\n"},
	} {
		if !strings.Contains(tt.got, tt.want) {
			t.Errorf("got %q, want it to contain %q", tt.got, tt.want)
		}
	}
}

func TestAcceptStopsWhenTermsUnread(t *testing.T) {
	for _, acceptTerms := range []bool{true, false} {
		a := &fakeAPI{invs: []orgsetup.Invitation{teamB}, readErr: errors.New("boom")}
		r, _, _ := newResponder(a, "y\n", true, acceptTerms)
		if err := r.accept(t.Context(), "org-b"); err == nil || !strings.Contains(err.Error(), "Not joined") || len(a.responded) != 0 {
			t.Errorf("acceptTerms=%v: err %v, responded %v", acceptTerms, err, a.responded)
		}
	}
}
