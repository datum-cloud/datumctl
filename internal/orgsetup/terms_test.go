package orgsetup

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const agreements = ucp + "/apis/agreements.miloapis.com/v1alpha1"

func readAgreement(t *testing.T, api *API, docs Documents) Agreement {
	t.Helper()
	agreement, err := api.ReadAgreement(t.Context(), docs)
	if err != nil {
		t.Fatal(err)
	}
	return agreement
}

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

	got, err := api.RecordUserTermsAcceptance(t.Context(), readAgreement(t, api, Documents{Terms: true, Privacy: true}))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Document != "Privacy Policy" || !got[0].Acknowledged {
		t.Fatalf("recorded %v, want only the privacy policy for the user", got)
	}
	got, err = api.RecordOrganizationTermsAcceptance(t.Context(), "org-abc12", readAgreement(t, api, Documents{Terms: true}))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Document != "Terms of Service" || got[0].Acknowledged {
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
	// Milo defines contentHash as the hash of the text the user saw. datumctl
	// shows a link, so it must not send one.
	for _, post := range posts {
		ref := post.Body["spec"].(map[string]any)["documentRevisionRef"].(map[string]any)
		if hash, ok := ref["contentHash"]; ok {
			t.Errorf("sent contentHash %v for %v", hash, ref["name"])
		}
	}
	if subject := posts[0].Body["spec"].(map[string]any)["subjectRef"].(map[string]any); subject["kind"] != "User" || subject["name"] != testUser {
		t.Errorf("privacy subject = %v", subject)
	}
}

func TestRecordTermsAcceptanceSkips(t *testing.T) {
	t.Run("agreements API not served", func(t *testing.T) {
		_, api := newFakeMilo(t)
		got, err := api.RecordUserTermsAcceptance(t.Context(), readAgreement(t, api, Documents{Terms: true, Privacy: true}))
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
		got, err := api.RecordUserTermsAcceptance(t.Context(), readAgreement(t, api, Documents{Terms: true, Privacy: true}))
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
		got, err := api.RecordUserTermsAcceptance(t.Context(), readAgreement(t, api, Documents{Terms: true, Privacy: true}))
		if err != nil || len(got) != 0 || len(f.find(http.MethodPost, "/documentacceptances")) != 0 {
			t.Fatalf("got %v, %v", got, err)
		}
	})
}

func TestTermsText(t *testing.T) {
	for name, tt := range map[string]struct{ got, want string }{
		"create":                       {TermsText(Documents{Terms: true, Privacy: true}), "By continuing, you agree to Datum's Terms of Service (https://datum.net/terms-of-service), acknowledge its Privacy Policy (https://datum.net/privacy-policy), and agree to receive periodic emails with updates."},
		"create, privacy acknowledged": {TermsText(Documents{Terms: true}), "By continuing, you agree to Datum's Terms of Service (https://datum.net/terms-of-service), and to receive periodic emails with updates."},
		"privacy only":                 {TermsText(Documents{Privacy: true}), "By continuing, you acknowledge Datum's Privacy Policy (https://datum.net/privacy-policy), and agree to receive periodic emails with updates."},
		"join":                         {JoinTermsText(Documents{Terms: true, Privacy: true}), "By joining, you agree to Datum's Terms of Service (https://datum.net/terms-of-service) and acknowledge its Privacy Policy (https://datum.net/privacy-policy)."},
		"join, privacy acknowledged":   {JoinTermsText(Documents{Terms: true}), "By joining, you agree to Datum's Terms of Service (https://datum.net/terms-of-service)."},
	} {
		if tt.got != tt.want {
			t.Errorf("%s:\n got %q\nwant %q", name, tt.got, tt.want)
		}
	}
}

func TestNeedsPrivacyAcknowledgement(t *testing.T) {
	const inEffect = `{"items":[
	  {"metadata":{"name":"privacy-policy"},"spec":{"title":"Privacy Policy","documentType":"PrivacyPolicy","requiresAcceptance":true},
	   "status":{"latestRevisionRef":{"name":"privacy-policy-v1-0-0","version":"v1.0.0"}}}]}`
	acceptance := agreements + "/documentacceptances/" + acceptanceName("privacy-policy-v1-0-0",
		subjectRef{APIGroup: userGroup, Kind: "User", Name: testUser}, testUser)

	for _, tt := range []struct {
		name             string
		documents        string // "" means the agreements API isn't served
		acceptanceStatus int    // 0 means there's no acceptance
		fallback         bool
		want, wantErr    bool
	}{
		{name: "API not served, fallback true", fallback: true, want: true},
		{name: "API not served, fallback false"},
		{name: "no revision in effect, fallback true", documents: strings.Replace(inEffect, `"latestRevisionRef":{"name":"privacy-policy-v1-0-0","version":"v1.0.0"}`, "", 1), fallback: true, want: true},
		{name: "no revision in effect, fallback false", documents: strings.Replace(inEffect, `"latestRevisionRef":{"name":"privacy-policy-v1-0-0","version":"v1.0.0"}`, "", 1)},
		{name: "current revision not acknowledged", documents: inEffect, want: true},
		{name: "current revision acknowledged", documents: inEffect, acceptanceStatus: http.StatusOK, fallback: true},
		{name: "can't tell", documents: inEffect, acceptanceStatus: http.StatusInternalServerError, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, api := newFakeMilo(t)
			if tt.documents != "" {
				f.on(http.MethodGet, agreements+"/documents", http.StatusOK, tt.documents)
			}
			f.on(http.MethodGet, agreements+"/documentrevisions/privacy-policy-v1-0-0", http.StatusOK,
				`{"spec":{"version":"v1.0.0","expectedSubjectKinds":[{"apiGroup":"iam.miloapis.com","kind":"User"}]}}`)
			if tt.acceptanceStatus != 0 {
				f.on(http.MethodGet, acceptance, tt.acceptanceStatus, `{}`)
			}
			got, err := api.NeedsPrivacyAcknowledgement(t.Context(), readAgreement(t, api, Documents{Terms: true, Privacy: true}), tt.fallback)
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

// TestRecordLeavesOutUnshownPrivacyPolicy checks that nothing is recorded for
// a Privacy Policy the person wasn't shown.
func TestRecordLeavesOutUnshownPrivacyPolicy(t *testing.T) {
	f, api := newFakeMilo(t)
	f.on(http.MethodGet, agreements+"/documents", http.StatusOK, `{"items":[
	  {"metadata":{"name":"privacy-policy"},"spec":{"title":"Privacy Policy","documentType":"PrivacyPolicy","requiresAcceptance":true},
	   "status":{"latestRevisionRef":{"name":"privacy-policy-v1-0-0","version":"v1.0.0"}}}]}`)
	f.on(http.MethodGet, agreements+"/documentrevisions/privacy-policy-v1-0-0", http.StatusOK,
		`{"spec":{"version":"v1.0.0","expectedSubjectKinds":[{"apiGroup":"iam.miloapis.com","kind":"User"}]}}`)
	got, err := api.RecordUserTermsAcceptance(t.Context(), readAgreement(t, api, Documents{Terms: true}))
	if err != nil || len(got) != 0 || len(f.find(http.MethodPost, "/documentacceptances")) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

// TestRecordLeavesOutUnshownTerms checks that a Terms revision a user could
// accept isn't recorded when the person was asked only about the Privacy
// Policy.
func TestRecordLeavesOutUnshownTerms(t *testing.T) {
	f, api := newFakeMilo(t)
	f.on(http.MethodGet, agreements+"/documents", http.StatusOK, `{"items":[
	  {"metadata":{"name":"terms-of-service"},"spec":{"title":"Terms of Service","documentType":"TermsOfService","requiresAcceptance":true},
	   "status":{"latestRevisionRef":{"name":"terms-of-service-v2-0-0","version":"v2.0.0"}}}]}`)
	f.on(http.MethodGet, agreements+"/documentrevisions/terms-of-service-v2-0-0", http.StatusOK,
		`{"spec":{"version":"v2.0.0","expectedSubjectKinds":[{"apiGroup":"iam.miloapis.com","kind":"User"}]}}`)
	f.on(http.MethodPost, agreements+"/documentacceptances", http.StatusCreated, `{}`)
	got, err := api.RecordUserTermsAcceptance(t.Context(), readAgreement(t, api, Documents{Privacy: true}))
	if err != nil || len(got) != 0 || len(f.find(http.MethodPost, "/documentacceptances")) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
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

// inEffect serves the Terms (for organizations) and the Privacy Policy (for
// users) at these versions. An empty version means none is in effect.
func (f *fakeMilo) inEffect(terms, privacy string) {
	var items []string
	for _, d := range []struct{ name, title, documentType, group, kind, version string }{
		{"terms-of-service", "Terms of Service", termsOfServiceType, orgGroup, "Organization", terms},
		{"privacy-policy", "Privacy Policy", privacyPolicyType, userGroup, "User", privacy},
	} {
		if d.version == "" {
			continue
		}
		revision := d.name + "-" + d.version
		items = append(items, fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"title":%q,"documentType":%q,"requiresAcceptance":true},
		  "status":{"latestRevisionRef":{"name":%q,"version":%q}}}`, d.name, d.title, d.documentType, revision, d.version))
		f.on(http.MethodGet, agreements+"/documentrevisions/"+revision, http.StatusOK, fmt.Sprintf(
			`{"spec":{"version":%q,"expectedSubjectKinds":[{"apiGroup":%q,"kind":%q}]}}`, d.version, d.group, d.kind))
	}
	f.on(http.MethodGet, agreements+"/documents", http.StatusOK, `{"items":[`+strings.Join(items, ",")+`]}`)
}

// TestRecordsOnlyRevisionsAskedAbout checks that a revision taking effect after
// the person was asked is never recorded, and the other document still is.
func TestRecordsOnlyRevisionsAskedAbout(t *testing.T) {
	for _, tt := range []struct {
		name                     string
		askedTerms, askedPrivacy string
		thenTerms, thenPrivacy   string
		wantChanged              string
		wantRecorded             string
	}{
		{"nothing changed", "v1", "v1", "v1", "v1", "", "privacy-policy-v1 terms-of-service-v1"},
		{"new terms", "v1", "v1", "v2", "v1", "Terms of Service", "privacy-policy-v1"},
		{"new privacy policy", "v1", "v1", "v1", "v2", "Privacy Policy", "terms-of-service-v1"},
		{"first terms take effect", "", "v1", "v1", "v1", "Terms of Service", "privacy-policy-v1"},
		{"first privacy policy takes effect", "v1", "", "v1", "v1", "Privacy Policy", "terms-of-service-v1"},
		{"terms withdrawn", "v1", "v1", "", "v1", "", "privacy-policy-v1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, api := newFakeMilo(t)
			f.on(http.MethodPost, agreements+"/documentacceptances", http.StatusCreated, `{}`)
			f.inEffect(tt.askedTerms, tt.askedPrivacy)
			agreement := readAgreement(t, api, Documents{Terms: true, Privacy: true})
			f.inEffect(tt.thenTerms, tt.thenPrivacy)

			_, userErr := api.RecordUserTermsAcceptance(t.Context(), agreement)
			_, orgErr := api.RecordOrganizationTermsAcceptance(t.Context(), "org-abc12", agreement)
			var changed []string
			for _, err := range []error{userErr, orgErr} {
				var c *TermsChangedError
				if errors.As(err, &c) {
					changed = append(changed, c.Documents...)
				} else if err != nil {
					t.Fatal(err)
				}
			}
			var posted []string
			for _, post := range f.find(http.MethodPost, "/documentacceptances") {
				posted = append(posted, post.Body["spec"].(map[string]any)["documentRevisionRef"].(map[string]any)["name"].(string))
			}
			if got := strings.Join(changed, ","); got != tt.wantChanged {
				t.Errorf("changed %q, want %q", got, tt.wantChanged)
			}
			if got := strings.Join(posted, " "); got != tt.wantRecorded {
				t.Errorf("recorded %q, want %q", got, tt.wantRecorded)
			}
		})
	}
}

// TestRecordRefusedAsOutdated covers Milo refusing a revision the document's
// status still names, which means a newer one has just taken effect.
func TestRecordRefusedAsOutdated(t *testing.T) {
	const refusal = `{"kind":"Status","status":"Failure","reason":"Invalid","code":422,"message":"denied",
	  "details":{"causes":[{"reason":%q,"field":%q,"message":"refused"}]}}`
	for _, tt := range []struct {
		name, reason, field string
		want                bool
	}{
		{"outdated", "FieldValueInvalid", "spec.documentRevisionRef.name", true},
		{"revision not found", "FieldValueNotFound", "spec.documentRevisionRef.name", false},
		{"not an owner", "FieldValueForbidden", "spec.accepterRef.name", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, api := newFakeMilo(t)
			f.inEffect("v1", "v1")
			f.on(http.MethodPost, agreements+"/documentacceptances", http.StatusUnprocessableEntity, fmt.Sprintf(refusal, tt.reason, tt.field))
			got, err := api.RecordOrganizationTermsAcceptance(t.Context(), "org-abc12", readAgreement(t, api, Documents{Terms: true}))
			var changed *TermsChangedError
			if err == nil || len(got) != 0 || errors.As(err, &changed) != tt.want {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}
