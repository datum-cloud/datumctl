package orgsetup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	resourceManagerPath   = "/apis/resourcemanager.miloapis.com/v1alpha1"
	displayNameAnnotation = "kubernetes.io/display-name"
)

// Memberships lists the organizations the signed-in user belongs to.
func (a *API) Memberships(ctx context.Context) ([]resourcemanagerv1alpha1.OrganizationMembership, error) {
	var list resourcemanagerv1alpha1.OrganizationMembershipList
	if err := a.do(ctx, http.MethodGet, a.userPath(resourceManagerPath+"/organizationmemberships?limit=1000"), "", nil, &list); err != nil {
		return nil, fmt.Errorf("list your organizations: %w", err)
	}
	return list.Items, nil
}

// CreateOrganization creates an organization on the signed-in user's control
// plane, which makes them its owner. Milo names it org-<random>. With dryRun
// the server validates it and stores nothing.
func (a *API) CreateOrganization(ctx context.Context, displayName string, contact Contact, dryRun bool) (*resourcemanagerv1alpha1.Organization, error) {
	org := &resourcemanagerv1alpha1.Organization{
		TypeMeta: metav1.TypeMeta{
			APIVersion: resourcemanagerv1alpha1.GroupVersion.String(),
			Kind:       "Organization",
		},
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "org-",
			Annotations:  map[string]string{displayNameAnnotation: displayName},
		},
		Spec: resourcemanagerv1alpha1.OrganizationSpec{
			ContactInfo: contact.OrganizationContactInfo(),
		},
	}
	u := a.userPath(resourceManagerPath + "/organizations?fieldManager=datumctl")
	if dryRun {
		u += "&dryRun=All"
	}
	var created resourcemanagerv1alpha1.Organization
	if err := a.do(ctx, http.MethodPost, u, "", org, &created); err != nil {
		var se *StatusError
		if errors.As(err, &se) && (se.StatusCode == http.StatusUnprocessableEntity || se.StatusCode == http.StatusBadRequest || se.StatusCode == http.StatusForbidden) {
			return nil, fmt.Errorf("%s", se.apiMessage())
		}
		return nil, err
	}
	return &created, nil
}

// ErrRolesTimeout means the user's roles on a new organization weren't
// applied in time.
var ErrRolesTimeout = errors.New("timed out waiting for your access to the new organization")

// WaitForRoles waits until the signed-in user's roles on organization are
// applied, so commands against it don't fail with permission errors. It polls
// the membership, as the portal does: checking access instead would cache a
// denial for 30 seconds.
func (a *API) WaitForRoles(ctx context.Context, organization string, timeout, interval time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		ms, err := a.Memberships(ctx)
		if err == nil {
			for _, m := range ms {
				if m.Spec.OrganizationRef.Name == organization && rolesApplied(&m) {
					return nil
				}
			}
		}
		if time.Now().After(deadline) {
			return ErrRolesTimeout
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

func rolesApplied(m *resourcemanagerv1alpha1.OrganizationMembership) bool {
	if cond := apimeta.FindStatusCondition(m.Status.Conditions, "RolesApplied"); cond != nil {
		return cond.Status == metav1.ConditionTrue
	}
	if len(m.Status.AppliedRoles) == 0 {
		return false
	}
	for _, r := range m.Status.AppliedRoles {
		if r.Status != "Applied" {
			return false
		}
	}
	return true
}
