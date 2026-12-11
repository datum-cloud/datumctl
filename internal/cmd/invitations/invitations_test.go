package invitations

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	"go.datum.net/datumctl/internal/orgsetup"
)

type fakeAPI struct {
	invs        []orgsetup.Invitation
	memberships []resourcemanagerv1alpha1.OrganizationMembership
	rolesErr    error

	responded []string
	termsFor  []string
}

func (f *fakeAPI) Account(context.Context) (orgsetup.Account, error) {
	return orgsetup.Account{State: orgsetup.AccountApproved, Email: "alex@acme.example"}, nil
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
	f.responded = append(f.responded, verb+":"+inv.Name)
	return nil
}

func (f *fakeAPI) Memberships(context.Context) ([]resourcemanagerv1alpha1.OrganizationMembership, error) {
	return f.memberships, nil
}

func (f *fakeAPI) WaitForRoles(context.Context, string, time.Duration, time.Duration) error {
	return f.rolesErr
}

func (f *fakeAPI) RecordTermsAcceptance(_ context.Context, org string) ([]orgsetup.Acceptance, error) {
	f.termsFor = append(f.termsFor, org)
	return nil, nil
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
	if strings.Join(a.responded, ",") != "accept:inv-1" || len(a.termsFor) != 1 || a.termsFor[0] != "" {
		t.Errorf("responded %v, terms %v", a.responded, a.termsFor)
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
	if !strings.Contains(errOut.String(), orgsetup.JoinTermsText) || len(a.responded) != 1 {
		t.Errorf("stderr %q, responded %v", errOut.String(), a.responded)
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
