package invitations

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	"go.datum.net/datumctl/internal/orgsetup"
)

const lostReply = -1

// miloAgreements serves the agreements API. Both documents ask for a User's
// acceptance, so recording the Terms for someone joining would show up here.
type miloAgreements struct {
	privacy      string // version in effect; "" means none
	acknowledged string // version the person has acknowledged
	// next takes effect once the document list has been read this often.
	next      string
	nextAfter int
	// fail answers reads whose path starts with failPath with this status, or
	// drops the connection if it's lostReply.
	failPath string
	fail     int
	// noDocuments serves an empty document list, as before any are published.
	noDocuments bool

	lists    int
	recorded []string
}

func (m *miloAgreements) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, path, _ := strings.Cut(r.URL.Path, "/agreements.miloapis.com/v1alpha1/")
	if m.fail != 0 && r.Method == http.MethodGet && strings.HasPrefix(path, m.failPath) {
		if m.fail == lostReply {
			panic(http.ErrAbortHandler)
		}
		http.Error(w, `{"kind":"Status","message":"failed"}`, m.fail)
		return
	}
	switch {
	case path == "documents" && m.noDocuments:
		fmt.Fprint(w, `{"items":[]}`)
	case path == "documents":
		if m.next != "" && m.lists == m.nextAfter {
			m.privacy = m.next
		}
		m.lists++
		items := []string{documentJSON("terms-of-service", "Terms of Service", "TermsOfService", "v1")}
		if m.privacy != "" {
			items = append(items, documentJSON("privacy-policy", "Privacy Policy", "PrivacyPolicy", m.privacy))
		}
		fmt.Fprintf(w, `{"items":[%s]}`, strings.Join(items, ","))
	case strings.HasPrefix(path, "documentrevisions/"):
		fmt.Fprint(w, `{"spec":{"version":"v1","expectedSubjectKinds":[{"apiGroup":"iam.miloapis.com","kind":"User"}]}}`)
	case r.Method == http.MethodPost && path == "documentacceptances":
		var body struct {
			Spec struct {
				DocumentRevisionRef struct{ Name string }
				SubjectRef          struct{ Kind, Name string }
			}
		}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &body)
		m.recorded = append(m.recorded, body.Spec.DocumentRevisionRef.Name+" for "+body.Spec.SubjectRef.Kind+"/"+body.Spec.SubjectRef.Name)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{}`)
	case m.acknowledged != "" && strings.HasPrefix(path, "documentacceptances/privacy-policy-"+m.acknowledged+"-"):
		fmt.Fprint(w, `{}`)
	default:
		http.Error(w, `{"kind":"Status","message":"not found"}`, http.StatusNotFound)
	}
}

func documentJSON(name, title, documentType, version string) string {
	return fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"title":%q,"documentType":%q,"requiresAcceptance":true},
	  "status":{"latestRevisionRef":{"name":"%s-%s","version":%q}}}`, name, title, documentType, name, version, version)
}

// agreementsAPI fakes joining, and sends the agreement calls through the real
// client.
type agreementsAPI struct {
	*fakeAPI
	real *orgsetup.API
}

func (a agreementsAPI) ReadAgreement(ctx context.Context, docs orgsetup.Documents) (orgsetup.Agreement, error) {
	return a.real.ReadAgreement(ctx, docs)
}

func (a agreementsAPI) NeedsPrivacyAcknowledgement(ctx context.Context, agreement orgsetup.Agreement, fallback bool) (bool, error) {
	return a.real.NeedsPrivacyAcknowledgement(ctx, agreement, fallback)
}

func (a agreementsAPI) RecordUserTermsAcceptance(ctx context.Context, agreement orgsetup.Agreement) ([]orgsetup.Acceptance, error) {
	return a.real.RecordUserTermsAcceptance(ctx, agreement)
}

func TestAcceptAsksOnlyAboutPrivacyPolicy(t *testing.T) {
	const v1, v2 = "privacy-policy-v1 for User/alex", "privacy-policy-v2 for User/alex"
	const needsFlag = "Joining an organization means acknowledging Datum's Privacy Policy."
	const changed = "Not joined: a new version of the Privacy Policy took effect"
	for _, tt := range []struct {
		name        string
		milo        miloAgreements
		member      bool // already in another organization
		script      bool // not a terminal
		acceptTerms bool
		answer      string

		wantAsked    bool
		wantRecorded []string
		wantErr      string // "" means they joined
	}{
		{name: "new joiner", milo: miloAgreements{privacy: "v1"}, answer: "y\n", wantAsked: true, wantRecorded: []string{v1}},
		{name: "new joiner declines", milo: miloAgreements{privacy: "v1"}, answer: "n\n", wantAsked: true, wantErr: "you need to acknowledge the Privacy Policy first"},
		{name: "member elsewhere who hasn't acknowledged", milo: miloAgreements{privacy: "v1"}, member: true, answer: "y\n", wantAsked: true, wantRecorded: []string{v1}},
		{name: "already acknowledged", milo: miloAgreements{privacy: "v1", acknowledged: "v1"}},
		{name: "already acknowledged, script", milo: miloAgreements{privacy: "v1", acknowledged: "v1"}, script: true},
		{name: "acknowledged an older version", milo: miloAgreements{privacy: "v2", acknowledged: "v1"}, member: true, answer: "y\n", wantAsked: true, wantRecorded: []string{v2}},
		{name: "script without the flag", milo: miloAgreements{privacy: "v1"}, script: true, wantErr: needsFlag},
		{name: "script with the flag", milo: miloAgreements{privacy: "v1"}, script: true, acceptTerms: true, wantRecorded: []string{v1}},
		{name: "changes while asking", milo: miloAgreements{privacy: "v1", next: "v2", nextAfter: 1}, answer: "y\n", wantAsked: true, wantErr: changed},
		{name: "changes after the flag was read", milo: miloAgreements{privacy: "v1", next: "v2", nextAfter: 1}, script: true, acceptTerms: true, wantErr: changed},
		// As when creating an organization.
		{name: "none in effect, first organization", answer: "y\n", wantAsked: true},
		{name: "none in effect, later organization", member: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			milo := tt.milo
			srv := httptest.NewServer(&milo)
			defer srv.Close()
			fake := &fakeAPI{invs: []orgsetup.Invitation{teamB}}
			if tt.member {
				fake.memberships = []resourcemanagerv1alpha1.OrganizationMembership{{}}
			}
			r, out, errOut := newResponder(fake, tt.answer, !tt.script, tt.acceptTerms)
			r.api = agreementsAPI{fake, &orgsetup.API{Server: srv.URL, UserID: "alex", HTTP: srv.Client()}}

			err := r.accept(t.Context(), "org-b")
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if joined := len(fake.responded) == 1; joined != (tt.wantErr == "") {
				t.Errorf("joined = %v", joined)
			}
			if !slices.Equal(milo.recorded, tt.wantRecorded) {
				t.Errorf("recorded %v, want %v", milo.recorded, tt.wantRecorded)
			}
			if asked := strings.Contains(errOut.String(), orgsetup.JoinText()+"\n\nJoin Team B? [y/N]"); asked != tt.wantAsked {
				t.Errorf("asked = %v, stderr %q", asked, errOut.String())
			}
			shown := out.String() + errOut.String()
			if err != nil {
				shown += err.Error()
			}
			if strings.Contains(shown, "Terms of Service") || strings.Contains(shown, "terms-of-service") {
				t.Errorf("mentions the Terms: %q", shown)
			}
			if tt.wantErr == needsFlag && (!strings.Contains(shown, orgsetup.JoinText()) || !strings.Contains(shown, "--accept-terms")) {
				t.Errorf("refusal = %q", shown)
			}
			if tt.wantErr == changed && !strings.Contains(shown, "To be asked about the new version, run:\n  datumctl invitations accept org-b") {
				t.Errorf("hint = %q", shown)
			}
		})
	}
}

// TestAcceptWhenAgreementsUnreadable covers joining a second or later
// organization. Only an API that isn't served, or has no Privacy Policy in
// effect, lets someone join without an answer. A refused or failed read never
// counts as an acknowledgement.
func TestAcceptWhenAgreementsUnreadable(t *testing.T) {
	for _, tt := range []struct {
		name        string
		milo        miloAgreements
		acceptTerms bool
		wantJoined  bool
	}{
		{name: "not served", milo: miloAgreements{failPath: "documents", fail: http.StatusNotFound}, wantJoined: true},
		{name: "not served, with the flag", milo: miloAgreements{failPath: "documents", fail: http.StatusNotFound}, acceptTerms: true, wantJoined: true},
		{name: "no documents", milo: miloAgreements{noDocuments: true}, wantJoined: true},
		{name: "no documents, with the flag", milo: miloAgreements{noDocuments: true}, acceptTerms: true, wantJoined: true},
		{name: "none in effect", wantJoined: true},
		{name: "none in effect, with the flag", acceptTerms: true, wantJoined: true},
		{name: "documents refused", milo: miloAgreements{privacy: "v1", failPath: "documents", fail: http.StatusForbidden}},
		{name: "documents refused, with the flag", milo: miloAgreements{privacy: "v1", failPath: "documents", fail: http.StatusForbidden}, acceptTerms: true},
		{name: "documents server error", milo: miloAgreements{privacy: "v1", failPath: "documents", fail: http.StatusInternalServerError}},
		{name: "documents timeout", milo: miloAgreements{privacy: "v1", failPath: "documents", fail: http.StatusGatewayTimeout}},
		{name: "documents reply lost", milo: miloAgreements{privacy: "v1", failPath: "documents", fail: lostReply}},
		{name: "revision refused", milo: miloAgreements{privacy: "v1", failPath: "documentrevisions/", fail: http.StatusForbidden}},
		{name: "revision server error", milo: miloAgreements{privacy: "v1", failPath: "documentrevisions/", fail: http.StatusInternalServerError}},
		{name: "acceptance refused", milo: miloAgreements{privacy: "v1", failPath: "documentacceptances/", fail: http.StatusForbidden}},
		{name: "acceptance server error", milo: miloAgreements{privacy: "v1", failPath: "documentacceptances/", fail: http.StatusInternalServerError}},
		{name: "acceptance reply lost", milo: miloAgreements{privacy: "v1", failPath: "documentacceptances/", fail: lostReply}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			milo := tt.milo
			srv := httptest.NewServer(&milo)
			defer srv.Close()
			fake := &fakeAPI{
				invs:        []orgsetup.Invitation{teamB},
				memberships: []resourcemanagerv1alpha1.OrganizationMembership{{}},
			}
			r, _, _ := newResponder(fake, "", false, tt.acceptTerms)
			r.api = agreementsAPI{fake, &orgsetup.API{Server: srv.URL, UserID: "alex", HTTP: srv.Client()}}

			err := r.accept(t.Context(), "org-b")
			if tt.wantJoined && err != nil {
				t.Errorf("err = %v", err)
			}
			if !tt.wantJoined && (err == nil || !strings.Contains(err.Error(), "Not joined: we couldn't check whether you've acknowledged Datum's Privacy Policy")) {
				t.Errorf("err = %v", err)
			}
			if joined := len(fake.responded) == 1; joined != tt.wantJoined {
				t.Errorf("joined = %v", joined)
			}
			if len(milo.recorded) != 0 {
				t.Errorf("recorded %v", milo.recorded)
			}
		})
	}
}
