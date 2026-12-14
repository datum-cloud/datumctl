package create

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/genericiooptions"

	"go.datum.net/datumctl/internal/onboarding"
	"go.datum.net/datumctl/internal/orgsetup"
)

type fakeOrgAPI struct {
	memberships []resourcemanagerv1alpha1.OrganizationMembership
	rolesErr    error
	// account is the account check's state; nil means approved.
	account      *orgsetup.AccountState
	userTermsErr error
	orgTermsErr  error

	created      []string
	createdName  string
	contact      orgsetup.Contact
	dryRun       bool
	country      string
	termsFor     []string
	callsInOrder []string
}

func (f *fakeOrgAPI) Memberships(context.Context) ([]resourcemanagerv1alpha1.OrganizationMembership, error) {
	return f.memberships, nil
}

func (f *fakeOrgAPI) CreateOrganization(_ context.Context, displayName string, contact orgsetup.Contact, dryRun bool) (*resourcemanagerv1alpha1.Organization, error) {
	f.callsInOrder = append(f.callsInOrder, "create")
	f.created = append(f.created, displayName)
	f.contact, f.dryRun = contact, dryRun
	name := f.createdName
	if dryRun {
		name = ""
	}
	return &resourcemanagerv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: name}}, nil
}

func (f *fakeOrgAPI) SaveCountry(_ context.Context, country string) error {
	f.callsInOrder = append(f.callsInOrder, "country")
	f.country = country
	return nil
}

func (f *fakeOrgAPI) WaitForRoles(context.Context, string, time.Duration, time.Duration) error {
	f.callsInOrder = append(f.callsInOrder, "roles")
	return f.rolesErr
}

func (f *fakeOrgAPI) RecordUserTermsAcceptance(context.Context) ([]orgsetup.Acceptance, error) {
	f.callsInOrder = append(f.callsInOrder, "userterms")
	f.termsFor = append(f.termsFor, "me")
	return nil, f.userTermsErr
}

func (f *fakeOrgAPI) RecordOrganizationTermsAcceptance(_ context.Context, org string) ([]orgsetup.Acceptance, error) {
	f.callsInOrder = append(f.callsInOrder, "orgterms")
	f.termsFor = append(f.termsFor, org)
	return nil, f.orgTermsErr
}

func (f *fakeOrgAPI) Account(context.Context) (orgsetup.Account, error) {
	if len(f.callsInOrder) == 0 || f.callsInOrder[len(f.callsInOrder)-1] != "account" {
		f.callsInOrder = append(f.callsInOrder, "account")
	}
	state := orgsetup.AccountApproved
	if f.account != nil {
		state = *f.account
	}
	return orgsetup.Account{State: state, Email: "alex@acme.example"}, nil
}

func init() {
	accountTimeout, accountInterval = 20*time.Millisecond, time.Millisecond
}

func readyCheck(reason string) statusChecker {
	return func(_ context.Context, orgID, name string) (onboarding.Result, error) {
		if reason == resourcemanagerv1alpha1.OrganizationOnboardingCompleteReasonReady {
			return onboarding.Result{State: onboarding.Complete, OrgID: orgID}, nil
		}
		return onboarding.Result{State: onboarding.OrgIncomplete, OrgID: orgID, Reason: reason,
			ActionURL: "https://cloud.example/org/" + orgID + "/projects"}, nil
	}
}

func completeOptions() *organizationOptions {
	return &organizationOptions{contact: orgsetup.Contact{
		Name: "Alex Smith", Email: "alex@acme.example", BusinessName: "Acme Labs",
		Address: orgsetup.Address{Line1: "1 Main St", City: "Austin", Region: "tx", PostalCode: "78701", Country: "us"},
	}}
}

func streams(in string) (genericiooptions.IOStreams, *bytes.Buffer, *bytes.Buffer) {
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	return genericiooptions.IOStreams{In: strings.NewReader(in), Out: out, ErrOut: errOut}, out, errOut
}

var someMembership = []resourcemanagerv1alpha1.OrganizationMembership{{}}

func TestCreateFirstOrganizationNeedsTerms(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-abc12"}
	s, _, _ := streams("")
	err := completeOptions().run(t.Context(), api, readyCheck("Ready"), "", s, false)
	if err == nil || !strings.Contains(err.Error(), "agreeing to Datum's terms") {
		t.Fatalf("err = %v", err)
	}
	if len(api.created) != 0 {
		t.Fatal("created an organization without the terms")
	}
}

func TestCreateFirstOrganizationAcceptTermsFlag(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-abc12"}
	o := completeOptions()
	o.acceptTerms = true
	s, out, _ := streams("")
	if err := o.run(t.Context(), api, readyCheck(resourcemanagerv1alpha1.OrganizationOnboardingCompleteReasonPaymentMethodNotReady), "", s, false); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(api.callsInOrder, ","); got != "account,userterms,create,country,roles,orgterms" {
		t.Errorf("calls = %s", got)
	}
	if api.created[0] != "Acme Labs" || api.country != "US" || api.contact.Address.Region != "tx" {
		t.Errorf("created %v, country %q, contact %+v", api.created, api.country, api.contact)
	}
	if strings.Join(api.termsFor, ",") != "me,org-abc12" {
		t.Errorf("terms recorded for %v", api.termsFor)
	}
	if !strings.Contains(out.String(), "Created organization Acme Labs (org-abc12)") ||
		!strings.Contains(out.String(), "add a payment method in the portal: https://cloud.example/org/org-abc12/projects") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestCreateFirstOrganizationInteractive(t *testing.T) {
	t.Run("yes", func(t *testing.T) {
		api := &fakeOrgAPI{createdName: "org-abc12"}
		s, _, errOut := streams("y\n")
		if err := completeOptions().run(t.Context(), api, readyCheck("Ready"), "My Org", s, true); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(errOut.String(), orgsetup.TermsText) || api.created[0] != "My Org" || len(api.termsFor) != 2 {
			t.Errorf("stderr %q, created %v, terms %v", errOut.String(), api.created, api.termsFor)
		}
	})
	t.Run("no", func(t *testing.T) {
		api := &fakeOrgAPI{createdName: "org-abc12"}
		s, _, _ := streams("\n")
		if err := completeOptions().run(t.Context(), api, readyCheck("Ready"), "", s, true); err == nil {
			t.Fatal("expected an error")
		}
		if len(api.created) != 0 {
			t.Fatal("created an organization after a no")
		}
	})
}

func TestCreateLaterOrganizationSkipsTerms(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-xyz99", memberships: someMembership}
	s, out, _ := streams("")
	if err := completeOptions().run(t.Context(), api, readyCheck("Ready"), "", s, false); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(api.callsInOrder, ","); got != "account,create,roles" {
		t.Errorf("calls = %s", got)
	}
	if !strings.Contains(out.String(), "datumctl ctx use org-xyz99") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestCreateOrganizationIncompleteContact(t *testing.T) {
	api := &fakeOrgAPI{memberships: someMembership}
	o := completeOptions()
	o.contact.Address.City = ""
	o.contact.Address.Region = ""
	s, _, _ := streams("")
	err := o.run(t.Context(), api, readyCheck("Ready"), "", s, false)
	if err == nil || !strings.Contains(err.Error(), "--city is required") || !strings.Contains(err.Error(), "--region is required") {
		t.Fatalf("err = %v", err)
	}
	if len(api.created) != 0 {
		t.Fatal("created an organization with incomplete details")
	}
}

func TestCreateOrganizationDryRun(t *testing.T) {
	api := &fakeOrgAPI{memberships: someMembership}
	o := completeOptions()
	o.dryRun = true
	s, out, _ := streams("")
	if err := o.run(t.Context(), api, readyCheck("Ready"), "", s, false); err != nil {
		t.Fatal(err)
	}
	if !api.dryRun || strings.Join(api.callsInOrder, ",") != "create" || !strings.Contains(out.String(), "dry run") {
		t.Errorf("dryRun %v, calls %v, out %q", api.dryRun, api.callsInOrder, out.String())
	}
}

func TestCreateOrganizationRolesTimeout(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-abc12", rolesErr: orgsetup.ErrRolesTimeout}
	o := completeOptions()
	o.acceptTerms = true
	s, out, errOut := streams("")
	if err := o.run(t.Context(), api, readyCheck("Ready"), "", s, false); err != nil {
		t.Fatal(err)
	}
	if strings.Join(api.termsFor, ",") != "me" || !strings.Contains(errOut.String(), "datumctl terms accept --organization org-abc12 --accept-terms") ||
		!strings.Contains(out.String(), "still being set up") {
		t.Errorf("terms %v, stderr %q, out %q", api.termsFor, errOut.String(), out.String())
	}
}

func TestCreateOrganizationNameOutput(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-abc12", memberships: someMembership}
	o := completeOptions()
	o.output = "name"
	s, out, _ := streams("")
	if err := o.run(t.Context(), api, readyCheck("Ready"), "", s, false); err != nil {
		t.Fatal(err)
	}
	if out.String() != "organization/org-abc12\n" {
		t.Errorf("out = %q", out.String())
	}
}

func TestCreateOrganizationStopsUnlessAccountApproved(t *testing.T) {
	for _, tt := range []struct {
		name  string
		state orgsetup.AccountState
		want  string
	}{
		{"still being checked", orgsetup.AccountChecking, "taking longer than usual"},
		{"under review", orgsetup.AccountUnderReview, "under review"},
		{"suspended", orgsetup.AccountSuspended, "suspended"},
	} {
		for _, later := range []bool{false, true} {
			name := tt.name + map[bool]string{false: ", first organization", true: ", later organization"}[later]
			t.Run(name, func(t *testing.T) {
				state := tt.state
				api := &fakeOrgAPI{createdName: "org-abc12", account: &state}
				if later {
					api.memberships = someMembership
				}
				o := completeOptions()
				o.acceptTerms = true
				s, _, _ := streams("")
				if err := o.run(t.Context(), api, readyCheck("Ready"), "", s, false); err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("err = %v", err)
				}
				if len(api.created) != 0 || len(api.termsFor) != 0 {
					t.Fatalf("created %v, terms %v", api.created, api.termsFor)
				}
			})
		}
	}
}

func TestCreateOrganizationStopsWhenTermsNotRecorded(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-abc12", userTermsErr: errors.New("boom")}
	o := completeOptions()
	o.acceptTerms = true
	s, _, _ := streams("")
	if err := o.run(t.Context(), api, readyCheck("Ready"), "", s, false); err == nil || !strings.Contains(err.Error(), "No organization created") {
		t.Fatalf("err = %v", err)
	}
	if len(api.created) != 0 {
		t.Fatal("created an organization without recording the terms")
	}
}

func TestCreateOrganizationTermsRetryHint(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-abc12", orgTermsErr: errors.New("boom")}
	o := completeOptions()
	o.acceptTerms = true
	s, out, errOut := streams("")
	if err := o.run(t.Context(), api, readyCheck("Ready"), "", s, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "boom") || !strings.Contains(errOut.String(), "datumctl terms accept --organization org-abc12 --accept-terms") ||
		!strings.Contains(out.String(), "Created organization") {
		t.Errorf("stderr %q, out %q", errOut.String(), out.String())
	}
}
