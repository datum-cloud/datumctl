package orgsetup

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testUser = "12345"

// fakeMilo records requests and answers them from routes keyed by
// "METHOD path" (path without the query).
type fakeMilo struct {
	mu       sync.Mutex
	requests []recorded
	routes   map[string]func(w http.ResponseWriter, body []byte)
}

type recorded struct {
	Method, Path, Query, ContentType string
	Body                             map[string]any
}

func newFakeMilo(t *testing.T) (*fakeMilo, *API) {
	t.Helper()
	f := &fakeMilo{routes: map[string]func(http.ResponseWriter, []byte){}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		rec := recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, ContentType: r.Header.Get("Content-Type")}
		if len(data) > 0 {
			_ = json.Unmarshal(data, &rec.Body)
		}
		f.mu.Lock()
		f.requests = append(f.requests, rec)
		route := f.routes[r.Method+" "+r.URL.Path]
		f.mu.Unlock()
		if route == nil {
			http.Error(w, `{"kind":"Status","message":"not found"}`, http.StatusNotFound)
			return
		}
		route(w, data)
	}))
	t.Cleanup(srv.Close)
	return f, &API{Server: srv.URL, UserID: testUser, HTTP: srv.Client()}
}

func (f *fakeMilo) on(method, path string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[method+" "+path] = func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func (f *fakeMilo) find(method, pathSuffix string) []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.requests {
		if r.Method == method && strings.HasSuffix(r.Path, pathSuffix) {
			out = append(out, r)
		}
	}
	return out
}

const ucp = "/apis/iam.miloapis.com/v1alpha1/users/" + testUser + "/control-plane"

func TestCreateOrganization(t *testing.T) {
	f, api := newFakeMilo(t)
	f.on(http.MethodPost, ucp+"/apis/resourcemanager.miloapis.com/v1alpha1/organizations", http.StatusCreated,
		`{"metadata":{"name":"org-abc12"}}`)

	org, err := api.CreateOrganization(t.Context(), "Acme Labs", fullContact(), false)
	if err != nil {
		t.Fatal(err)
	}
	if org.Name != "org-abc12" {
		t.Fatalf("got name %q", org.Name)
	}
	req := f.find(http.MethodPost, "/organizations")[0]
	if req.Query != "fieldManager=datumctl" {
		t.Errorf("query = %q", req.Query)
	}
	meta := req.Body["metadata"].(map[string]any)
	if meta["generateName"] != "org-" || meta["annotations"].(map[string]any)["kubernetes.io/display-name"] != "Acme Labs" {
		t.Errorf("metadata = %v", meta)
	}
	contact := req.Body["spec"].(map[string]any)["contactInfo"].(map[string]any)
	addr := contact["address"].(map[string]any)
	if contact["email"] != "alex@acme.example" || addr["region"] != "TX" || addr["postalCode"] != "78701" {
		t.Errorf("contactInfo = %v", contact)
	}
}

func TestCreateOrganizationDryRunAndErrors(t *testing.T) {
	f, api := newFakeMilo(t)
	f.on(http.MethodPost, ucp+"/apis/resourcemanager.miloapis.com/v1alpha1/organizations", http.StatusUnprocessableEntity,
		`{"kind":"Status","message":"Organization is invalid: spec.contactInfo.address.country: Invalid value"}`)

	_, err := api.CreateOrganization(t.Context(), "Acme Labs", fullContact(), true)
	if err == nil || err.Error() != "Organization is invalid: spec.contactInfo.address.country: Invalid value" {
		t.Fatalf("err = %v", err)
	}
	if q := f.find(http.MethodPost, "/organizations")[0].Query; q != "fieldManager=datumctl&dryRun=All" {
		t.Errorf("query = %q", q)
	}
}

func TestWaitForRoles(t *testing.T) {
	f, api := newFakeMilo(t)
	path := ucp + "/apis/resourcemanager.miloapis.com/v1alpha1/organizationmemberships"
	f.on(http.MethodGet, path, http.StatusOK, `{"items":[{"spec":{"organizationRef":{"name":"org-abc12"}},"status":{"appliedRoles":[{"name":"owner","status":"Pending"}]}}]}`)

	go func() {
		time.Sleep(30 * time.Millisecond)
		f.on(http.MethodGet, path, http.StatusOK, `{"items":[{"spec":{"organizationRef":{"name":"org-abc12"}},"status":{"conditions":[{"type":"RolesApplied","status":"True","reason":"AllRolesApplied","lastTransitionTime":"2026-12-11T00:00:00Z","message":""}]}}]}`)
	}()
	if err := api.WaitForRoles(t.Context(), "org-abc12", 2*time.Second, 5*time.Millisecond); err != nil {
		t.Fatal(err)
	}

	f.on(http.MethodGet, path, http.StatusOK, `{"items":[]}`)
	if err := api.WaitForRoles(t.Context(), "org-abc12", 20*time.Millisecond, 5*time.Millisecond); err != ErrRolesTimeout {
		t.Fatalf("err = %v, want ErrRolesTimeout", err)
	}
}

func TestSaveCountry(t *testing.T) {
	f, api := newFakeMilo(t)
	f.on(http.MethodPatch, "/apis/iam.miloapis.com/v1alpha1/users/"+testUser, http.StatusOK, `{}`)
	if err := api.SaveCountry(t.Context(), "GB"); err != nil {
		t.Fatal(err)
	}
	req := f.find(http.MethodPatch, "/users/"+testUser)[0]
	if req.ContentType != "application/merge-patch+json" || req.Query != "fieldManager=datumctl" {
		t.Errorf("content type %q, query %q", req.ContentType, req.Query)
	}
	ann := req.Body["metadata"].(map[string]any)["annotations"].(map[string]any)
	if ann["profile/country"] != "GB" {
		t.Errorf("annotations = %v", ann)
	}
}
