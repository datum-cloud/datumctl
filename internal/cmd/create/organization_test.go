package create

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/genericiooptions"

	"go.datum.net/datumctl/internal/datumconfig"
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
	createErr    error
	// acknowledged means the person has acknowledged the current Privacy
	// Policy; otherwise no revision is in effect.
	acknowledged bool
	privacyErr   error
	readErr      error

	created      []string
	createdName  string
	contact      orgsetup.Contact
	dryRun       bool
	country      string
	termsFor     []string
	privacy      []bool
	callsInOrder []string
}

func (f *fakeOrgAPI) Memberships(context.Context) ([]resourcemanagerv1alpha1.OrganizationMembership, error) {
	return f.memberships, nil
}

func (f *fakeOrgAPI) CreateOrganization(_ context.Context, displayName string, contact orgsetup.Contact, dryRun bool) (*resourcemanagerv1alpha1.Organization, error) {
	f.callsInOrder = append(f.callsInOrder, "create")
	f.created = append(f.created, displayName)
	f.contact, f.dryRun = contact, dryRun
	if f.createErr != nil {
		return nil, f.createErr
	}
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

func (f *fakeOrgAPI) ReadAgreement(_ context.Context, docs orgsetup.Documents) (orgsetup.Agreement, error) {
	f.callsInOrder = append(f.callsInOrder, "read")
	return orgsetup.Agreement{Documents: docs}, f.readErr
}

func (f *fakeOrgAPI) NeedsPrivacyAcknowledgement(_ context.Context, _ orgsetup.Agreement, fallback bool) (bool, error) {
	return !f.acknowledged && fallback, f.privacyErr
}

func (f *fakeOrgAPI) RecordUserTermsAcceptance(_ context.Context, agreement orgsetup.Agreement) ([]orgsetup.Acceptance, error) {
	f.privacy = append(f.privacy, agreement.Privacy)
	f.callsInOrder = append(f.callsInOrder, "userterms")
	f.termsFor = append(f.termsFor, "me")
	return nil, f.userTermsErr
}

func (f *fakeOrgAPI) RecordOrganizationTermsAcceptance(_ context.Context, org string, agreement orgsetup.Agreement) ([]orgsetup.Acceptance, error) {
	f.privacy = append(f.privacy, agreement.Privacy)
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
	if got := strings.Join(api.callsInOrder, ","); got != "read,account,userterms,create,country,roles,orgterms" {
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
		if !strings.Contains(errOut.String(), orgsetup.TermsText(orgsetup.Documents{Terms: true, Privacy: true})) || api.created[0] != "My Org" || len(api.termsFor) != 2 {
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

func TestCreateLaterOrganizationNeedsTerms(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-xyz99", memberships: someMembership}
	s, _, _ := streams("")
	err := completeOptions().run(t.Context(), api, readyCheck("Ready"), "", s, false)
	if err == nil || !strings.Contains(err.Error(), orgsetup.TermsText(orgsetup.Documents{Terms: true})) || !strings.Contains(err.Error(), "--accept-terms") {
		t.Fatalf("err = %v", err)
	}
	if len(api.created) != 0 || len(api.termsFor) != 0 {
		t.Fatalf("created %v, terms %v", api.created, api.termsFor)
	}
}

func TestCreateLaterOrganizationAcceptTermsFlag(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-xyz99", memberships: someMembership}
	o := completeOptions()
	o.acceptTerms = true
	s, out, _ := streams("")
	if err := o.run(t.Context(), api, readyCheck("Ready"), "", s, false); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(api.callsInOrder, ","); got != "read,account,userterms,create,roles,orgterms" {
		t.Errorf("calls = %s", got)
	}
	if !api.privacy[0] || !api.privacy[1] {
		t.Errorf("privacy = %v: the flag covers both documents", api.privacy)
	}
	if !strings.Contains(out.String(), "datumctl ctx use org-xyz99") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestCreateOrganizationAsksForPrivacyOnce(t *testing.T) {
	for _, tt := range []struct {
		name string
		api  *fakeOrgAPI
	}{
		{"first organization, already acknowledged", &fakeOrgAPI{acknowledged: true}},
		{"later organization, no revision in effect", &fakeOrgAPI{memberships: someMembership}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.api.createdName = "org-xyz99"
			s, _, errOut := streams("y\n")
			if err := completeOptions().run(t.Context(), tt.api, readyCheck("Ready"), "", s, true); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(errOut.String(), orgsetup.TermsText(orgsetup.Documents{Terms: true})) || strings.Contains(errOut.String(), "Privacy Policy") {
				t.Errorf("stderr %q", errOut.String())
			}
			if strings.Join(tt.api.termsFor, ",") != "me,org-xyz99" || tt.api.privacy[0] || tt.api.privacy[1] {
				t.Errorf("terms %v, privacy %v: recorded a document that wasn't shown", tt.api.termsFor, tt.api.privacy)
			}
		})
	}
}

func TestCreateOrganizationStopsWhenPrivacyUnknown(t *testing.T) {
	api := &fakeOrgAPI{privacyErr: errors.New("boom")}
	s, _, _ := streams("y\n")
	err := completeOptions().run(t.Context(), api, readyCheck("Ready"), "", s, true)
	if err == nil || !strings.Contains(err.Error(), "No organization created") || len(api.created) != 0 {
		t.Fatalf("err %v, created %v", err, api.created)
	}
}

// TestCreateOrganizationInterrupted checks that ^C while waiting for the owner
// role still says the organization exists and how to finish.
func TestCreateOrganizationInterrupted(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-abc12", rolesErr: context.Canceled}
	o := completeOptions()
	o.acceptTerms = true
	s, _, errOut := streams("")
	if err := o.run(t.Context(), api, readyCheck("Ready"), "", s, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if strings.Join(api.termsFor, ",") != "me" || !strings.Contains(errOut.String(), "Acme Labs (org-abc12) was created") ||
		!strings.Contains(errOut.String(), "datumctl terms accept --organization org-abc12") {
		t.Errorf("terms %v, stderr %q", api.termsFor, errOut.String())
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
	// Even for a first organization: a dry run has nothing to agree to.
	api := &fakeOrgAPI{}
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
	if strings.Join(api.termsFor, ",") != "me" || !strings.Contains(errOut.String(), "Acme Labs (org-abc12) was created") ||
		!strings.Contains(errOut.String(), "datumctl terms accept --organization org-abc12") ||
		!strings.Contains(out.String(), "still being set up") {
		t.Errorf("terms %v, stderr %q, out %q", api.termsFor, errOut.String(), out.String())
	}
}

func TestCreateOrganizationNameOutput(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-abc12", memberships: someMembership}
	o := completeOptions()
	o.acceptTerms = true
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
	if !strings.Contains(errOut.String(), "Acme Labs (org-abc12) was created") || !strings.Contains(errOut.String(), "boom") || !strings.Contains(errOut.String(), "datumctl terms accept --organization org-abc12") ||
		!strings.Contains(out.String(), "Created organization") {
		t.Errorf("stderr %q, out %q", errOut.String(), out.String())
	}
}

func TestCreateOrganizationFinishCommandKeepsSession(t *testing.T) {
	datumconfig.SetSessionOverride("o'neil; $(id)@acme.example", datumconfig.SessionOverrideFromFlag)
	t.Cleanup(datumconfig.ClearSessionOverride)
	for name, api := range map[string]*fakeOrgAPI{
		"failed":      {createdName: "org-abc12", orgTermsErr: errors.New("boom")},
		"timed out":   {createdName: "org-abc12", rolesErr: orgsetup.ErrRolesTimeout},
		"interrupted": {createdName: "org-abc12", rolesErr: context.Canceled},
	} {
		o := completeOptions()
		o.acceptTerms = true
		s, _, errOut := streams("")
		_ = o.run(t.Context(), api, readyCheck("Ready"), "", s, false)
		if want := "\n  datumctl --session " + `'o'\''neil; $(id)@acme.example'` + " terms accept --organization org-abc12\n"; !strings.Contains(errOut.String(), want) {
			t.Errorf("%s: stderr %q, want %q", name, errOut.String(), want)
		}
	}
}

func TestCreateOrganizationOutcomeUnknown(t *testing.T) {
	unknown := fmt.Errorf("%w: connection reset", orgsetup.ErrCreateOutcomeUnknown)

	t.Run("reply lost", func(t *testing.T) {
		o := completeOptions()
		o.acceptTerms = true
		s, _, _ := streams("")
		err := o.run(t.Context(), &fakeOrgAPI{createErr: unknown}, readyCheck("Ready"), "", s, false)
		if err == nil {
			t.Fatal("expected an error")
		}
		for _, want := range []string{
			"We don't know if organization",
			"Don't create it again until you know",
			"\n  datumctl get organizations\n",
			"If it isn't listed, that doesn't prove it wasn't created",
			"Wait at least 90 seconds",
			"\n  datumctl terms accept --organization ORGANIZATION",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to contain %q", err, want)
			}
		}
	})
	t.Run("server error without a message", func(t *testing.T) {
		o := completeOptions()
		o.acceptTerms = true
		s, _, _ := streams("")
		failed := fmt.Errorf("%w: %w", orgsetup.ErrCreateOutcomeUnknown, &orgsetup.StatusError{StatusCode: 502})
		err := o.run(t.Context(), &fakeOrgAPI{createErr: failed}, readyCheck("Ready"), "", s, false)
		if err == nil || !strings.Contains(err.Error(), "(HTTP 502).\n") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("server error", func(t *testing.T) {
		o := completeOptions()
		o.acceptTerms = true
		s, _, _ := streams("")
		failed := fmt.Errorf("%w: %w", orgsetup.ErrCreateOutcomeUnknown,
			&orgsetup.StatusError{StatusCode: 500, Body: `{"kind":"Status","message":"webhook timed out"}`})
		err := o.run(t.Context(), &fakeOrgAPI{createErr: failed}, readyCheck("Ready"), "", s, false)
		if err == nil || !strings.Contains(err.Error(), "webhook timed out") || strings.Contains(err.Error(), "didn't arrive") ||
			!strings.Contains(err.Error(), "datumctl get organizations") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		o := completeOptions()
		o.acceptTerms = true
		s, _, errOut := streams("")
		err := o.run(ctx, &fakeOrgAPI{createErr: unknown}, readyCheck("Ready"), "", s, false)
		if !errors.Is(err, context.Canceled) || !strings.Contains(errOut.String(), "datumctl get organizations") {
			t.Fatalf("err = %v, stderr %q", err, errOut.String())
		}
	})
	t.Run("refused", func(t *testing.T) {
		o := completeOptions()
		o.acceptTerms = true
		s, _, errOut := streams("")
		err := o.run(t.Context(), &fakeOrgAPI{createErr: errors.New("country isn't valid")}, readyCheck("Ready"), "", s, false)
		if err == nil || strings.Contains(err.Error()+errOut.String(), "get organizations") {
			t.Fatalf("err = %v, stderr %q", err, errOut.String())
		}
	})
}

func TestCreateOrganizationInterruptedAtPrompt(t *testing.T) {
	in, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(10*time.Millisecond, cancel)
	api := &fakeOrgAPI{createdName: "org-abc12"}
	s, _, _ := streams("")
	s.In = in
	if err := completeOptions().run(ctx, api, readyCheck("Ready"), "", s, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(api.created) != 0 || len(api.termsFor) != 0 {
		t.Fatalf("created %v, terms %v", api.created, api.termsFor)
	}
}

func TestNextStepKeepsSession(t *testing.T) {
	datumconfig.SetSessionOverride("sam@acme.example@api.datum.net", datumconfig.SessionOverrideFromFlag)
	t.Cleanup(datumconfig.ClearSessionOverride)
	got := nextStep(onboarding.Result{State: onboarding.Complete, OrgID: "org-abc12"})
	if want := "\n  datumctl auth switch sam@acme.example@api.datum.net\n  datumctl ctx use org-abc12"; !strings.HasSuffix(got, want) {
		t.Errorf("got %q, want it to contain %q", got, want)
	}
}

func TestCreateOrganizationInterruptedWhileRecording(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	o := completeOptions()
	o.acceptTerms = true
	s, _, errOut := streams("")
	err := o.run(ctx, &fakeOrgAPI{createdName: "org-abc12", orgTermsErr: context.Canceled}, readyCheck("Ready"), "", s, false)
	if !errors.Is(err, context.Canceled) || !strings.Contains(errOut.String(), "datumctl terms accept --organization org-abc12") {
		t.Fatalf("err = %v, stderr %q", err, errOut.String())
	}
}

// TestCreateOrganizationTermsChanged checks that Terms taking effect during the
// wait for access leave the organization unrecorded, and that the command to
// finish asks again rather than agreeing for the person.
func TestCreateOrganizationTermsChanged(t *testing.T) {
	api := &fakeOrgAPI{createdName: "org-abc12", orgTermsErr: &orgsetup.TermsChangedError{Documents: []string{"Terms of Service"}}}
	o := completeOptions()
	o.acceptTerms = true
	s, _, errOut := streams("")
	if err := o.run(t.Context(), api, readyCheck("Ready"), "", s, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "a new version of the Terms of Service took effect") ||
		!strings.Contains(errOut.String(), "\n  datumctl terms accept --organization org-abc12\n") {
		t.Errorf("stderr %q", errOut.String())
	}
}

func TestCreateOrganizationPrivacyPolicyChanged(t *testing.T) {
	api := &fakeOrgAPI{userTermsErr: &orgsetup.TermsChangedError{Documents: []string{"Privacy Policy"}}}
	s, _, _ := streams("y\n")
	err := completeOptions().run(t.Context(), api, readyCheck("Ready"), "", s, true)
	if err == nil || len(api.created) != 0 || !strings.Contains(err.Error(), "No organization created: a new version of the Privacy Policy took effect") ||
		!strings.Contains(err.Error(), "\n  datumctl terms accept\n") {
		t.Fatalf("err %v, created %v", err, api.created)
	}
}

// TestCreateOrganizationReadsTermsOnce checks when the revisions are read:
// before the account check with --accept-terms, otherwise before the prompt,
// and never again.
func TestCreateOrganizationReadsTermsOnce(t *testing.T) {
	for _, tt := range []struct {
		acceptTerms bool
		want        string
	}{
		{true, "read,account,userterms,create,country,roles,orgterms"},
		{false, "account,read,userterms,create,country,roles,orgterms"},
	} {
		api := &fakeOrgAPI{createdName: "org-abc12"}
		o := completeOptions()
		o.acceptTerms = tt.acceptTerms
		s, _, _ := streams("y\n")
		if err := o.run(t.Context(), api, readyCheck("Ready"), "", s, true); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(api.callsInOrder, ","); got != tt.want {
			t.Errorf("--accept-terms=%v: calls %q, want %q", tt.acceptTerms, got, tt.want)
		}
	}
}

func TestCreateOrganizationStopsWhenTermsUnread(t *testing.T) {
	for _, acceptTerms := range []bool{true, false} {
		api := &fakeOrgAPI{readErr: errors.New("boom")}
		o := completeOptions()
		o.acceptTerms = acceptTerms
		s, _, _ := streams("y\n")
		err := o.run(t.Context(), api, readyCheck("Ready"), "", s, true)
		if err == nil || !strings.Contains(err.Error(), "No organization created") || len(api.created) != 0 || len(api.termsFor) != 0 {
			t.Errorf("--accept-terms=%v: err %v, created %v", acceptTerms, err, api.created)
		}
	}
}
