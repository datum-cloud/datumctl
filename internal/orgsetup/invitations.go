package orgsetup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
)

// joinMethodLabel marks invitations Milo creates for people whose email
// domain an organization lets join.
const (
	joinMethodLabel  = "iam.miloapis.com/join-method"
	emailDomainLabel = "iam.miloapis.com/email-domain"
)

// Invitation is an organization the signed-in user can join.
type Invitation struct {
	// Name and Namespace identify the UserInvitation.
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	// Organization is the organization's ID; OrganizationName its display
	// name.
	Organization     string `json:"organization"`
	OrganizationName string `json:"organizationName"`
	// InvitedBy is who sent it. Empty for email-domain offers.
	InvitedBy string `json:"invitedBy,omitempty"`
	// EmailDomain is set when anyone at that domain may join.
	EmailDomain string     `json:"emailDomain,omitempty"`
	Role        string     `json:"role,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
}

// Invitations lists the pending invitations the signed-in user can accept:
// invitations sent to email and offers from organizations their email domain
// lets them join, as the portal's "Join your team on Datum" page shows.
func (a *API) Invitations(ctx context.Context, email string, now time.Time) ([]Invitation, error) {
	var list iamv1alpha1.UserInvitationList
	if err := a.do(ctx, http.MethodGet, a.userPath("/apis/iam.miloapis.com/v1alpha1/userinvitations"), "", nil, &list); err != nil {
		return nil, fmt.Errorf("list your invitations: %w", err)
	}
	email = strings.ToLower(strings.TrimSpace(email))
	var out []Invitation
	for _, inv := range list.Items {
		if inv.Spec.State != iamv1alpha1.UserInvitationStatePending ||
			strings.ToLower(strings.TrimSpace(inv.Spec.Email)) != email ||
			(inv.Spec.ExpirationDate != nil && !inv.Spec.ExpirationDate.Time.After(now)) {
			continue
		}
		out = append(out, toInvitation(&inv))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Organization < out[j].Organization })
	return out, nil
}

func toInvitation(inv *iamv1alpha1.UserInvitation) Invitation {
	i := Invitation{
		Name:             inv.Name,
		Namespace:        inv.Namespace,
		Organization:     inv.Spec.OrganizationRef.Name,
		OrganizationName: inv.Status.Organization.DisplayName,
	}
	if i.OrganizationName == "" {
		i.OrganizationName = i.Organization
	}
	if inv.Labels[joinMethodLabel] == "EmailDomain" {
		i.EmailDomain = inv.Labels[emailDomainLabel]
	} else {
		i.InvitedBy = inv.Status.InviterUser.DisplayName
		if i.InvitedBy == "" {
			i.InvitedBy = inv.Status.InviterUser.EmailAddress
		}
		if i.InvitedBy == "" {
			i.InvitedBy = inv.Spec.InvitedBy.Name
		}
	}
	if len(inv.Spec.Roles) > 0 {
		i.Role = inv.Spec.Roles[0].Name
	}
	if inv.Spec.ExpirationDate != nil {
		t := inv.Spec.ExpirationDate.Time
		i.ExpiresAt = &t
	}
	return i
}

// Describe is a one-line description of the invitation for people.
func (i Invitation) Describe() string {
	who := fmt.Sprintf("%s (%s)", i.OrganizationName, i.Organization)
	role := ""
	if i.Role != "" {
		role = " as " + i.Role
	}
	if i.EmailDomain != "" {
		return fmt.Sprintf("%s: anyone at %s can join%s", who, i.EmailDomain, role)
	}
	if i.InvitedBy != "" {
		return fmt.Sprintf("%s: %s invited you%s", who, i.InvitedBy, role)
	}
	return fmt.Sprintf("%s: you're invited%s", who, role)
}

// RespondToInvitation accepts or declines an invitation, the same change the
// portal makes. It goes through the user's control plane because they aren't
// a member of the organization yet.
func (a *API) RespondToInvitation(ctx context.Context, inv Invitation, accept bool) error {
	state := iamv1alpha1.UserInvitationStateDeclined
	if accept {
		state = iamv1alpha1.UserInvitationStateAccepted
	}
	patch := map[string]any{
		"apiVersion": "iam.miloapis.com/v1alpha1",
		"kind":       "UserInvitation",
		"spec":       map[string]any{"state": state},
	}
	u := a.userPath(fmt.Sprintf("/apis/iam.miloapis.com/v1alpha1/namespaces/%s/userinvitations/%s?fieldManager=datumctl",
		url.PathEscape(inv.Namespace), url.PathEscape(inv.Name)))
	if err := a.do(ctx, http.MethodPatch, u, "application/merge-patch+json", patch, nil); err != nil {
		var se *StatusError
		if errors.As(err, &se) {
			return fmt.Errorf("%s", se.apiMessage())
		}
		return err
	}
	return nil
}

// FindInvitation picks the invitation matching ref, which may be an
// organization ID or an invitation name.
func FindInvitation(invs []Invitation, ref string) (Invitation, bool) {
	for _, inv := range invs {
		if inv.Organization == ref || inv.Name == ref {
			return inv, true
		}
	}
	return Invitation{}, false
}
