package orgsetup

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const invitationsList = `{"items":[
  {"metadata":{"name":"inv-1","namespace":"organization-org-b"},
   "spec":{"organizationRef":{"name":"org-b"},"email":"Alex@Acme.example","state":"Pending","roles":[{"name":"datum-cloud-member"}],"invitedBy":{"name":"u9"}},
   "status":{"organization":{"displayName":"Team B"},"inviterUser":{"displayName":"Sam"}}},
  {"metadata":{"name":"email-domain-12345","namespace":"organization-org-a",
     "labels":{"iam.miloapis.com/join-method":"EmailDomain","iam.miloapis.com/email-domain":"acme.example"}},
   "spec":{"organizationRef":{"name":"org-a"},"email":"alex@acme.example","state":"Pending","roles":[{"name":"datum-cloud-viewer"}]},
   "status":{"organization":{"displayName":"Acme"}}},
  {"metadata":{"name":"inv-old","namespace":"organization-org-c"},
   "spec":{"organizationRef":{"name":"org-c"},"email":"alex@acme.example","state":"Pending","expirationDate":"2026-01-01T00:00:00Z"}},
  {"metadata":{"name":"inv-done","namespace":"organization-org-d"},
   "spec":{"organizationRef":{"name":"org-d"},"email":"alex@acme.example","state":"Accepted"}},
  {"metadata":{"name":"inv-other","namespace":"organization-org-e"},
   "spec":{"organizationRef":{"name":"org-e"},"email":"someone@else.example","state":"Pending"}}
]}`

func TestInvitations(t *testing.T) {
	f, api := newFakeMilo(t)
	f.on(http.MethodGet, ucp+"/apis/iam.miloapis.com/v1alpha1/userinvitations", http.StatusOK, invitationsList)

	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	invs, err := api.Invitations(t.Context(), " alex@acme.example ", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(invs) != 2 || invs[0].Organization != "org-a" || invs[1].Organization != "org-b" {
		t.Fatalf("got %+v", invs)
	}
	if got := invs[0].Describe(); got != "Acme (org-a): anyone at acme.example can join as datum-cloud-viewer" {
		t.Errorf("domain offer = %q", got)
	}
	if got := invs[1].Describe(); got != "Team B (org-b): Sam invited you as datum-cloud-member" {
		t.Errorf("invitation = %q", got)
	}

	if inv, ok := FindInvitation(invs, "org-b"); !ok || inv.Name != "inv-1" {
		t.Errorf("find by org = %+v %v", inv, ok)
	}
	if inv, ok := FindInvitation(invs, "email-domain-12345"); !ok || inv.Organization != "org-a" {
		t.Errorf("find by name = %+v %v", inv, ok)
	}
	if _, ok := FindInvitation(invs, "org-c"); ok {
		t.Error("found an expired invitation")
	}
}

func TestRespondToInvitation(t *testing.T) {
	f, api := newFakeMilo(t)
	path := ucp + "/apis/iam.miloapis.com/v1alpha1/namespaces/organization-org-b/userinvitations/inv-1"
	f.on(http.MethodPatch, path, http.StatusOK, `{}`)
	inv := Invitation{Name: "inv-1", Namespace: "organization-org-b", Organization: "org-b"}

	if err := api.RespondToInvitation(t.Context(), inv, true); err != nil {
		t.Fatal(err)
	}
	if err := api.RespondToInvitation(t.Context(), inv, false); err != nil {
		t.Fatal(err)
	}
	reqs := f.find(http.MethodPatch, "/userinvitations/inv-1")
	if len(reqs) != 2 || reqs[0].ContentType != "application/merge-patch+json" || reqs[0].Query != "fieldManager=datumctl" {
		t.Fatalf("requests = %+v", reqs)
	}
	for i, want := range []string{"Accepted", "Declined"} {
		if got := reqs[i].Body["spec"].(map[string]any)["state"]; got != want {
			t.Errorf("request %d state = %v, want %s", i, got, want)
		}
	}

	f.on(http.MethodPatch, path, http.StatusUnprocessableEntity, `{"kind":"Status","message":"invitation is no longer pending"}`)
	if err := api.RespondToInvitation(t.Context(), inv, true); err == nil || !strings.Contains(err.Error(), "no longer pending") {
		t.Fatalf("err = %v", err)
	}
}
