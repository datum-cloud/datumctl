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
	// acknowledged means the person has acknowledged the current Privacy
	// Policy; otherwise no revision is in effect.
	acknowledged bool

	calls     []string
	responded []string
	termsFor  []string
	privacy   []bool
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
	return !f.acknowledged && fallback, nil
}

func (f *fakeAPI) RecordUserTermsAcceptance(_ context.Context, agreement orgsetup.Agreement) ([]orgsetup.Acceptance, error) {
	f.privacy = append(f.privacy, agreement.Privacy)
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

func TestAcceptFirstOrganizationNeedsTerms(t *testing.T) {
	a := &fakeAPI{invs: []orgsetup.Invitation{teamB}}
	r, _, _ := newResponder(a, "", false, false)
	if err := r.accept(t.Context(), "org-b"); err == nil || !strings.Contains(err.Error(), "agreeing to Datum's terms") {
		t.Fatalf("err = %v", err)
	}
	if len(a.responded) != 0 {
		t.Fatal("accepted without the terms")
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

func TestAcceptInteractive(t *testing.T) {
	a := &fakeAPI{invs: []orgsetup.Invitation{teamB}}
	r, _, errOut := newResponder(a, "yes\n", true, false)
	if err := r.accept(t.Context(), "inv-1"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), orgsetup.JoinTermsText(orgsetup.Documents{Terms: true, Privacy: true})) || len(a.responded) != 1 {
		t.Errorf("stderr %q, responded %v", errOut.String(), a.responded)
	}
}

func TestAcceptLeavesOutAcknowledgedPrivacyPolicy(t *testing.T) {
	a := &fakeAPI{invs: []orgsetup.Invitation{teamB}, acknowledged: true}
	r, _, errOut := newResponder(a, "yes\n", true, false)
	if err := r.accept(t.Context(), "inv-1"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), orgsetup.JoinTermsText(orgsetup.Documents{Terms: true})) || strings.Contains(errOut.String(), "Privacy Policy") ||
		len(a.privacy) != 1 || a.privacy[0] {
		t.Errorf("stderr %q, privacy %v", errOut.String(), a.privacy)
	}
}

func TestAcceptLaterOrganizationSkipsTerms(t *testing.T) {
	a := &fakeAPI{invs: []orgsetup.Invitation{teamB}, memberships: []resourcemanagerv1alpha1.OrganizationMembership{{}}, rolesErr: orgsetup.ErrRolesTimeout}
	r, out, _ := newResponder(a, "", false, false)
	if err := r.accept(t.Context(), "org-b"); err != nil {
		t.Fatal(err)
	}
	if len(a.termsFor) != 0 || !strings.Contains(out.String(), "still being set up") {
		t.Errorf("terms %v, out %q", a.termsFor, out.String())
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
	datumconfig.SetSessionOverride("sam@acme.example@api.datum.net", datumconfig.SessionOverrideFromFlag)
	t.Cleanup(datumconfig.ClearSessionOverride)
	const session = "datumctl --session sam@acme.example@api.datum.net "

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
		{list.String(), session + "invitations accept"},
		{list.String(), session + "invitations decline"},
		{readyOut.String(), "'datumctl auth switch sam@acme.example@api.datum.net' and then 'datumctl ctx use org-b'"},
		{waitingOut.String(), session + "get organizations org-b"},
		{notFound.Error(), session + "invitations'"},
	} {
		if !strings.Contains(tt.got, tt.want) {
			t.Errorf("got %q, want it to contain %q", tt.got, tt.want)
		}
	}
}

func TestAcceptStopsWhenPrivacyPolicyChanged(t *testing.T) {
	a := &fakeAPI{invs: []orgsetup.Invitation{teamB}, termsErr: &orgsetup.TermsChangedError{Documents: []string{"Privacy Policy"}}}
	r, _, _ := newResponder(a, "y\n", true, false)
	err := r.accept(t.Context(), "org-b")
	if err == nil || len(a.responded) != 0 || !strings.Contains(err.Error(), "Not joined: a new version of the Privacy Policy took effect") ||
		!strings.Contains(err.Error(), "'datumctl terms accept'") {
		t.Fatalf("err %v, responded %v", err, a.responded)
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
