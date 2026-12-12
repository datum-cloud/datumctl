package orgsetup

import (
	"net/http"
	"testing"
)

const agreements = ucp + "/apis/agreements.miloapis.com/v1alpha1"

func TestRecordTermsAcceptance(t *testing.T) {
	f, api := newFakeMilo(t)
	f.on(http.MethodGet, agreements+"/documents", http.StatusOK, `{"items":[
	  {"metadata":{"name":"terms-of-service"},"spec":{"title":"Terms of Service","documentType":"TermsOfService","requiresAcceptance":true},
	   "status":{"latestRevisionRef":{"name":"terms-of-service-v2-0-0","version":"v2.0.0"}}},
	  {"metadata":{"name":"privacy-policy"},"spec":{"title":"Privacy Policy","documentType":"PrivacyPolicy","requiresAcceptance":true},
	   "status":{"latestRevisionRef":{"name":"privacy-policy-v1-0-0","version":"v1.0.0"}}},
	  {"metadata":{"name":"dpa"},"spec":{"title":"DPA","documentType":"DataProcessingAgreement","requiresAcceptance":true},
	   "status":{"latestRevisionRef":{"name":"dpa-v1-0-0","version":"v1.0.0"}}},
	  {"metadata":{"name":"acme-terms"},"spec":{"title":"Acme terms","documentType":"TermsOfService","requiresAcceptance":true,"appliesTo":{"organizations":["org-acme"]}},
	   "status":{"latestRevisionRef":{"name":"acme-terms-v1-0-0","version":"v1.0.0"}}},
	  {"metadata":{"name":"cookies"},"spec":{"title":"Cookies","documentType":"PrivacyPolicy"},
	   "status":{"latestRevisionRef":{"name":"cookies-v1-0-0","version":"v1.0.0"}}}
	]}`)
	f.on(http.MethodGet, agreements+"/documentrevisions/terms-of-service-v2-0-0", http.StatusOK,
		`{"spec":{"version":"v2.0.0","expectedSubjectKinds":[{"apiGroup":"resourcemanager.miloapis.com","kind":"Organization"}]}}`)
	f.on(http.MethodGet, agreements+"/documentrevisions/privacy-policy-v1-0-0", http.StatusOK,
		`{"spec":{"version":"v1.0.0","expectedSubjectKinds":[{"apiGroup":"iam.miloapis.com","kind":"User"}]}}`)
	f.on(http.MethodPost, agreements+"/documentacceptances", http.StatusCreated, `{}`)

	got, err := api.RecordUserTermsAcceptance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Document != "Privacy Policy" {
		t.Fatalf("recorded %v, want only the privacy policy for the user", got)
	}
	got, err = api.RecordOrganizationTermsAcceptance(t.Context(), "org-abc12")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Document != "Terms of Service" {
		t.Fatalf("recorded %v, want only the terms for the organization", got)
	}

	posts := f.find(http.MethodPost, "/documentacceptances")
	if len(posts) != 2 {
		t.Fatalf("got %d acceptance creates", len(posts))
	}
	terms := posts[1].Body
	if name := terms["metadata"].(map[string]any)["name"]; name != acceptanceName("terms-of-service-v2-0-0",
		subjectRef{APIGroup: orgGroup, Kind: "Organization", Name: "org-abc12"}, testUser) {
		t.Errorf("name = %v", name)
	}
	spec := terms["spec"].(map[string]any)
	if spec["subjectRef"].(map[string]any)["name"] != "org-abc12" ||
		spec["documentRevisionRef"].(map[string]any)["version"] != "v2.0.0" ||
		spec["context"].(map[string]any)["method"] != "CLI" ||
		spec["signature"].(map[string]any)["type"] != "Checkbox" {
		t.Errorf("spec = %v", spec)
	}
	if subject := posts[0].Body["spec"].(map[string]any)["subjectRef"].(map[string]any); subject["kind"] != "User" || subject["name"] != testUser {
		t.Errorf("privacy subject = %v", subject)
	}
}

func TestRecordTermsAcceptanceSkips(t *testing.T) {
	t.Run("agreements API not served", func(t *testing.T) {
		_, api := newFakeMilo(t)
		got, err := api.RecordUserTermsAcceptance(t.Context())
		if err != nil || got != nil {
			t.Fatalf("got %v, %v", got, err)
		}
	})

	t.Run("already accepted", func(t *testing.T) {
		f, api := newFakeMilo(t)
		f.on(http.MethodGet, agreements+"/documents", http.StatusOK, `{"items":[
		  {"metadata":{"name":"privacy-policy"},"spec":{"title":"Privacy Policy","documentType":"PrivacyPolicy","requiresAcceptance":true},
		   "status":{"latestRevisionRef":{"name":"privacy-policy-v1-0-0","version":"v1.0.0"}}}]}`)
		f.on(http.MethodGet, agreements+"/documentrevisions/privacy-policy-v1-0-0", http.StatusOK,
			`{"spec":{"version":"v1.0.0","expectedSubjectKinds":[{"apiGroup":"iam.miloapis.com","kind":"User"}]}}`)
		f.on(http.MethodPost, agreements+"/documentacceptances", http.StatusConflict, `{"kind":"Status","reason":"AlreadyExists"}`)
		got, err := api.RecordUserTermsAcceptance(t.Context())
		if err != nil || len(got) != 1 {
			t.Fatalf("got %v, %v", got, err)
		}
	})

	t.Run("the user's acceptance skips organization documents", func(t *testing.T) {
		f, api := newFakeMilo(t)
		f.on(http.MethodGet, agreements+"/documents", http.StatusOK, `{"items":[
		  {"metadata":{"name":"terms-of-service"},"spec":{"title":"Terms of Service","documentType":"TermsOfService","requiresAcceptance":true},
		   "status":{"latestRevisionRef":{"name":"terms-of-service-v2-0-0","version":"v2.0.0"}}}]}`)
		f.on(http.MethodGet, agreements+"/documentrevisions/terms-of-service-v2-0-0", http.StatusOK,
			`{"spec":{"version":"v2.0.0","expectedSubjectKinds":[{"apiGroup":"resourcemanager.miloapis.com","kind":"Organization"}]}}`)
		got, err := api.RecordUserTermsAcceptance(t.Context())
		if err != nil || len(got) != 0 || len(f.find(http.MethodPost, "/documentacceptances")) != 0 {
			t.Fatalf("got %v, %v", got, err)
		}
	})
}

// TestAcceptanceName pins the name to Milo's AcceptanceName: the server
// refuses any other. The suffix is the first 10 hex characters of
// sha256("iam.miloapis.com/User/alice/alice"), computed separately.
func TestAcceptanceName(t *testing.T) {
	got := acceptanceName("terms-of-service-v2-0-0", subjectRef{APIGroup: userGroup, Kind: "User", Name: "alice"}, "alice")
	if want := "terms-of-service-v2-0-0-2ddc28eb07"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
