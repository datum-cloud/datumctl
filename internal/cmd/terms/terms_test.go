package terms

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"go.datum.net/datumctl/internal/orgsetup"
)

type fakeAPI struct {
	orgErr       error
	acknowledged bool
	recorded     []string
}

func (f *fakeAPI) NeedsPrivacyAcknowledgement(_ context.Context, fallback bool) (bool, error) {
	return !f.acknowledged && fallback, nil
}

func (f *fakeAPI) RecordUserTermsAcceptance(_ context.Context, docs orgsetup.Documents) ([]orgsetup.Acceptance, error) {
	if !docs.Privacy {
		return nil, nil
	}
	f.recorded = append(f.recorded, "me")
	return []orgsetup.Acceptance{{Document: "Privacy Policy", Subject: "User/12345", Acknowledged: true}}, nil
}

func (f *fakeAPI) RecordOrganizationTermsAcceptance(_ context.Context, org string, docs orgsetup.Documents) ([]orgsetup.Acceptance, error) {
	f.recorded = append(f.recorded, org)
	if f.orgErr != nil {
		return nil, f.orgErr
	}
	return []orgsetup.Acceptance{{Document: "Terms of Service", Subject: "Organization/" + org}}, nil
}

func TestAcceptNeedsAgreement(t *testing.T) {
	a := &fakeAPI{}
	var out, errOut bytes.Buffer
	err := acceptOptions{organization: "org-abc12"}.run(t.Context(), a, strings.NewReader(""), &out, &errOut, false)
	if err == nil || !strings.Contains(err.Error(), "--accept-terms") || len(a.recorded) != 0 {
		t.Fatalf("err %v, recorded %v", err, a.recorded)
	}

	// Without an organization the Terms aren't recorded, so don't ask about them.
	err = acceptOptions{}.run(t.Context(), a, strings.NewReader("n\n"), &out, &errOut, true)
	if err == nil || len(a.recorded) != 0 || !strings.Contains(errOut.String(), orgsetup.TermsText(orgsetup.Documents{Privacy: true})) || strings.Contains(errOut.String(), "Terms of Service") {
		t.Fatalf("err %v, recorded %v, stderr %q", err, a.recorded, errOut.String())
	}
}

func TestAcceptForOrganization(t *testing.T) {
	a := &fakeAPI{}
	var out bytes.Buffer
	if err := (acceptOptions{organization: "org-abc12", acceptTerms: true}).run(t.Context(), a, strings.NewReader(""), &out, &bytes.Buffer{}, false); err != nil {
		t.Fatal(err)
	}
	if strings.Join(a.recorded, ",") != "me,org-abc12" ||
		!strings.Contains(out.String(), "you acknowledged the Privacy Policy") ||
		!strings.Contains(out.String(), "org-abc12 agreed to the Terms of Service") {
		t.Errorf("recorded %v, out %q", a.recorded, out.String())
	}
}

func TestAcceptForOrganizationLeavesOutAcknowledgedPrivacyPolicy(t *testing.T) {
	a := &fakeAPI{acknowledged: true}
	var errOut bytes.Buffer
	if err := (acceptOptions{organization: "org-abc12"}).run(t.Context(), a, strings.NewReader("y\n"), &bytes.Buffer{}, &errOut, true); err != nil {
		t.Fatal(err)
	}
	if strings.Join(a.recorded, ",") != "org-abc12" || !strings.Contains(errOut.String(), orgsetup.TermsText(orgsetup.Documents{Terms: true})) {
		t.Errorf("recorded %v, stderr %q", a.recorded, errOut.String())
	}
}

func TestAcceptForOrganizationFails(t *testing.T) {
	a := &fakeAPI{orgErr: errors.New("forbidden")}
	err := (acceptOptions{organization: "org-abc12", acceptTerms: true}).run(t.Context(), a, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, false)
	if err == nil || !strings.Contains(err.Error(), "on behalf of org-abc12") {
		t.Fatalf("err = %v", err)
	}
}
