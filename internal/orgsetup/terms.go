package orgsetup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"go.datum.net/datumctl/internal/version"
)

// The links and agreement the cloud portal shows on its first onboarding
// page, above "Agree and continue".
const (
	TermsOfServiceURL = "https://datum.net/terms-of-service"
	PrivacyPolicyURL  = "https://datum.net/privacy-policy"
)

// TermsText is the portal's agreement sentence with the links written out.
var TermsText = fmt.Sprintf(
	"By continuing, you agree to Datum's Terms of Service (%s) and Privacy Policy (%s), and to receive periodic emails with updates.",
	TermsOfServiceURL, PrivacyPolicyURL)

// JoinTermsText is the portal's agreement on its "Join your team on Datum"
// page, with the links written out.
var JoinTermsText = fmt.Sprintf(
	"By joining, you agree to Datum's Terms of Service (%s) and Privacy Policy (%s).",
	TermsOfServiceURL, PrivacyPolicyURL)

// countryAnnotation is where the portal saves the person's country on their
// User.
const countryAnnotation = "profile/country"

// SaveCountry records the person's country on their User, as the portal's
// "Agree and continue" does, so the portal doesn't ask again.
func (a *API) SaveCountry(ctx context.Context, country string) error {
	patch := map[string]any{
		"metadata": map[string]any{
			"annotations": map[string]string{countryAnnotation: country},
		},
	}
	u := fmt.Sprintf("%s/apis/iam.miloapis.com/v1alpha1/users/%s?fieldManager=datumctl",
		a.Server, url.PathEscape(a.UserID))
	return a.do(ctx, http.MethodPatch, u, "application/merge-patch+json", patch, nil)
}

// acceptedDocumentTypes are the documents the agreement sentence names.
// Documents of any other type need their own agreement, so datumctl never
// records one for them.
var acceptedDocumentTypes = map[string]bool{
	"TermsOfService": true,
	"PrivacyPolicy":  true,
}

const agreementsPath = "/apis/agreements.miloapis.com/v1alpha1"

type document struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Title              string `json:"title"`
		DocumentType       string `json:"documentType"`
		RequiresAcceptance bool   `json:"requiresAcceptance"`
		AppliesTo          *struct {
			Organizations []string `json:"organizations"`
		} `json:"appliesTo"`
	} `json:"spec"`
	Status struct {
		LatestRevisionRef *struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"latestRevisionRef"`
	} `json:"status"`
}

type documentRevision struct {
	Spec struct {
		Version              string        `json:"version"`
		ExpectedSubjectKinds []subjectKind `json:"expectedSubjectKinds"`
	} `json:"spec"`
}

type subjectKind struct {
	APIGroup string `json:"apiGroup"`
	Kind     string `json:"kind"`
}

type subjectRef struct {
	APIGroup string `json:"apiGroup"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
}

const (
	userGroup = "iam.miloapis.com"
	orgGroup  = "resourcemanager.miloapis.com"
)

// Acceptance is one DocumentAcceptance datumctl recorded, or would have.
type Acceptance struct {
	Document string
	Revision string
	Subject  string
}

// RecordUserTermsAcceptance records that the signed-in user accepted the
// current Terms of Service and Privacy Policy on their own behalf. It needs
// no organization, so record it before creating or joining one.
//
// It returns the acceptances it recorded, including ones that already
// existed. It records nothing, without error, when the agreements API isn't
// served or no document asks for a user's acceptance.
func (a *API) RecordUserTermsAcceptance(ctx context.Context) ([]Acceptance, error) {
	return a.recordTermsAcceptance(ctx, subjectRef{APIGroup: userGroup, Kind: "User", Name: a.UserID})
}

// RecordOrganizationTermsAcceptance records that the signed-in user accepted
// the current Terms of Service and Privacy Policy on organization's behalf,
// where a document asks for an organization's acceptance. It needs the
// organization's owner role, so call it once the role has been applied.
func (a *API) RecordOrganizationTermsAcceptance(ctx context.Context, organization string) ([]Acceptance, error) {
	return a.recordTermsAcceptance(ctx, subjectRef{APIGroup: orgGroup, Kind: "Organization", Name: organization})
}

func (a *API) recordTermsAcceptance(ctx context.Context, subject subjectRef) ([]Acceptance, error) {
	var docs struct {
		Items []document `json:"items"`
	}
	if err := a.do(ctx, http.MethodGet, a.userPath(agreementsPath+"/documents"), "", nil, &docs); err != nil {
		if IsStatus(err, http.StatusNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("list agreement documents: %w", err)
	}

	var recorded []Acceptance
	for _, doc := range docs.Items {
		if !doc.Spec.RequiresAcceptance || !acceptedDocumentTypes[doc.Spec.DocumentType] ||
			doc.Status.LatestRevisionRef == nil ||
			(doc.Spec.AppliesTo != nil && len(doc.Spec.AppliesTo.Organizations) > 0) {
			continue
		}
		revName := doc.Status.LatestRevisionRef.Name
		var rev documentRevision
		if err := a.do(ctx, http.MethodGet, a.userPath(agreementsPath+"/documentrevisions/"+url.PathEscape(revName)), "", nil, &rev); err != nil {
			return recorded, fmt.Errorf("get agreement revision %s: %w", revName, err)
		}
		if !rev.expects(subject) {
			continue
		}
		if err := a.createAcceptance(ctx, revName, rev.Spec.Version, subject); err != nil {
			return recorded, fmt.Errorf("record acceptance of %s: %w", doc.Spec.Title, err)
		}
		recorded = append(recorded, Acceptance{Document: doc.Spec.Title, Revision: revName, Subject: subject.Kind + "/" + subject.Name})
	}
	return recorded, nil
}

// expects reports whether the revision asks for subject's kind to accept it.
func (r documentRevision) expects(subject subjectRef) bool {
	for _, kind := range r.Spec.ExpectedSubjectKinds {
		if kind.APIGroup == subject.APIGroup && kind.Kind == subject.Kind {
			return true
		}
	}
	return false
}

func (a *API) createAcceptance(ctx context.Context, revision, revisionVersion string, subject subjectRef) error {
	body := map[string]any{
		"apiVersion": "agreements.miloapis.com/v1alpha1",
		"kind":       "DocumentAcceptance",
		"metadata":   map[string]any{"name": acceptanceName(revision, subject, a.UserID)},
		"spec": map[string]any{
			"documentRevisionRef": map[string]any{"name": revision, "version": revisionVersion},
			"subjectRef":          subject,
			"context": map[string]any{
				"method":    "CLI",
				"userAgent": truncate(version.UserAgent(), 1024),
				"language":  "en-US",
			},
			"signature": map[string]any{"type": "Checkbox"},
		},
	}
	err := a.do(ctx, http.MethodPost, a.userPath(agreementsPath+"/documentacceptances"), "", body, nil)
	if IsStatus(err, http.StatusConflict) {
		// Already accepted: acceptances are named after the revision,
		// subject and accepter, so a repeat is AlreadyExists.
		return nil
	}
	return err
}

// acceptanceName is the only name Milo accepts for a DocumentAcceptance: the
// revision name, a dash, and the first 10 hex characters of SHA-256 over
// "<subject apiGroup>/<subject kind>/<subject name>/<accepter name>". It
// mirrors AcceptanceName in go.miloapis.com/milo/pkg/apis/agreements/v1alpha1.
func acceptanceName(revision string, subject subjectRef, accepter string) string {
	key := strings.Join([]string{subject.APIGroup, subject.Kind, subject.Name, accepter}, "/")
	sum := sha256.Sum256([]byte(key))
	return revision + "-" + hex.EncodeToString(sum[:])[:10]
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
