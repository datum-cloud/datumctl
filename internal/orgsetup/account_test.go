package orgsetup

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"
)

const userPath = "/apis/iam.miloapis.com/v1alpha1/users/" + testUser

func TestAccount(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   AccountState
	}{
		{"approved", 200, `{"spec":{"email":"a@b.example"},"status":{"platformAccess":"Approved","state":"Active"}}`, AccountApproved},
		{"pending", 200, `{"status":{"platformAccess":"Pending"}}`, AccountChecking},
		{"empty", 200, `{}`, AccountChecking},
		{"rejected means under review", 200, `{"status":{"platformAccess":"Rejected"}}`, AccountUnderReview},
		{"suspended", 200, `{"status":{"platformAccess":"Suspended"}}`, AccountSuspended},
		{"inactive", 200, `{"status":{"platformAccess":"Approved","state":"Inactive"}}`, AccountSuspended},
		{"not readable yet", 403, `{}`, AccountChecking},
		{"not created yet", 404, `{}`, AccountChecking},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, api := newFakeMilo(t)
			f.on(http.MethodGet, userPath, tt.status, tt.body)
			got, err := api.Account(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got.State != tt.want {
				t.Fatalf("state = %v, want %v", got.State, tt.want)
			}
		})
	}
}

func TestWaitForAccount(t *testing.T) {
	t.Run("waits until approved, saying so once", func(t *testing.T) {
		f, api := newFakeMilo(t)
		f.on(http.MethodGet, userPath, 200, `{"status":{"platformAccess":"Pending"}}`)
		go func() {
			time.Sleep(30 * time.Millisecond)
			f.on(http.MethodGet, userPath, 200, `{"spec":{"email":"a@b.example"},"status":{"platformAccess":"Approved"}}`)
		}()
		var out bytes.Buffer
		acct, err := api.WaitForAccount(t.Context(), &out, time.Second, 5*time.Millisecond)
		if err != nil || acct.Email != "a@b.example" {
			t.Fatalf("acct %+v, err %v", acct, err)
		}
		if strings.Count(out.String(), "Verifying your account") != 1 {
			t.Errorf("out = %q", out.String())
		}
	})

	t.Run("stops for review", func(t *testing.T) {
		f, api := newFakeMilo(t)
		f.on(http.MethodGet, userPath, 200, `{"status":{"platformAccess":"Rejected"}}`)
		_, err := api.WaitForAccount(t.Context(), &bytes.Buffer{}, time.Second, time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "Your account is under review.") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("stops when suspended", func(t *testing.T) {
		f, api := newFakeMilo(t)
		f.on(http.MethodGet, userPath, 200, `{"status":{"platformAccess":"Suspended"}}`)
		_, err := api.WaitForAccount(t.Context(), &bytes.Buffer{}, time.Second, time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "support@datum.net") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("gives up after the timeout", func(t *testing.T) {
		f, api := newFakeMilo(t)
		f.on(http.MethodGet, userPath, 200, `{"status":{"platformAccess":"Pending"}}`)
		_, err := api.WaitForAccount(t.Context(), &bytes.Buffer{}, 10*time.Millisecond, time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "longer than usual") {
			t.Fatalf("err = %v", err)
		}
	})
}
