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
	userErr      error
	readErr      error
	acknowledged bool
	recorded     []string
}

func (f *fakeAPI) ReadAgreement(_ context.Context, docs orgsetup.Documents) (orgsetup.Agreement, error) {
	return orgsetup.Agreement{Documents: docs}, f.readErr
}

func (f *fakeAPI) NeedsPrivacyAcknowledgement(_ context.Context, _ orgsetup.Agreement, fallback bool) (bool, error) {
	return !f.acknowledged && fallback, nil
}

func (f *fakeAPI) RecordUserTermsAcceptance(_ context.Context, agreement orgsetup.Agreement) ([]orgsetup.Acceptance, error) {
	if !agreement.Privacy {
		return nil, nil
	}
	if f.userErr != nil {
		return nil, f.userErr
	}
	f.recorded = append(f.recorded, "me")
	return []orgsetup.Acceptance{{Document: "Privacy Policy", Subject: "User/12345", Acknowledged: true}}, nil
}

func (f *fakeAPI) RecordOrganizationTermsAcceptance(_ context.Context, org string, agreement orgsetup.Agreement) ([]orgsetup.Acceptance, error) {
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

// TestAcceptWhenDocumentChanged checks that the unchanged document is still
// recorded, and that the person is sent back to be asked about the other.
func TestAcceptWhenDocumentChanged(t *testing.T) {
	for name, tt := range map[string]struct {
		api                    *fakeAPI
		wantOut, wantInMessage string
	}{
		"terms": {&fakeAPI{orgErr: &orgsetup.TermsChangedError{Documents: []string{"Terms of Service"}}},
			"you acknowledged the Privacy Policy", "new version of the Terms of Service"},
		"privacy policy": {&fakeAPI{userErr: &orgsetup.TermsChangedError{Documents: []string{"Privacy Policy"}}},
			"org-abc12 agreed to the Terms of Service", "new version of the Privacy Policy"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			err := (acceptOptions{organization: "org-abc12"}).run(t.Context(), tt.api, strings.NewReader("y\n"), &out, &bytes.Buffer{}, true)
			if err == nil || !strings.Contains(err.Error(), tt.wantInMessage) || !strings.Contains(err.Error(), "\n  datumctl terms accept --organization org-abc12") {
				t.Errorf("err = %v", err)
			}
			if !strings.Contains(out.String(), tt.wantOut) || strings.Count(out.String(), "Recorded") != 1 {
				t.Errorf("out %q", out.String())
			}
		})
	}
}
