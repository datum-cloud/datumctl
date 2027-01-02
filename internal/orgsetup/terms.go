package orgsetup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"go.datum.net/datumctl/internal/version"
)

// The documents the agreement sentences link to.
const (
	TermsOfServiceURL = "https://datum.net/terms-of-service"
	PrivacyPolicyURL  = "https://datum.net/privacy-policy"
)

// Documents says which documents a person is asked about. Only those are
// recorded.
type Documents struct {
	Terms   bool
	Privacy bool
}

// Agreement is what a person is asked about: the documents, and the revisions
// of them in effect at that moment. Acceptances can't be deleted, so only these
// revisions are ever recorded.
type Agreement struct {
	Documents
	revisions []currentRevision
}

// TermsChangedError says a revision the person wasn't asked about has taken
// effect, so nothing was recorded for these documents.
type TermsChangedError struct {
	Documents []string
}

func (e *TermsChangedError) Error() string {
	return fmt.Sprintf("a new version of the %s took effect before your answer was recorded", strings.Join(e.Documents, " and the "))
}

// TermsText is the sentence a person answers when they create an organization
// or run 'datumctl terms accept'. The Terms of Service are agreed to, while the
// Privacy Policy is only acknowledged.
//
// People are signed up to the emails automatically, so the sentence must keep
// saying so until that becomes a separate choice.
func TermsText(docs Documents) string {
	switch {
	case !docs.Privacy:
		return fmt.Sprintf(
			"By continuing, you agree to Datum's Terms of Service (%s), and to receive periodic emails with updates.",
			TermsOfServiceURL)
	case !docs.Terms:
		return fmt.Sprintf(
			"By continuing, you acknowledge Datum's Privacy Policy (%s), and agree to receive periodic emails with updates.",
			PrivacyPolicyURL)
	default:
		return fmt.Sprintf(
			"By continuing, you agree to Datum's Terms of Service (%s), acknowledge its Privacy Policy (%s), and agree to receive periodic emails with updates.",
			TermsOfServiceURL, PrivacyPolicyURL)
	}
}

// JoinTermsText is the sentence a person answers when they join their first
// organization. It names the Terms of Service because the portal's join page
// does. While the Terms ask only for an organization's acceptance, nothing is
// stored about them for someone joining: an owner accepts for the organization.
func JoinTermsText(docs Documents) string {
	if !docs.Privacy {
		return fmt.Sprintf("By joining, you agree to Datum's Terms of Service (%s).", TermsOfServiceURL)
	}
	return fmt.Sprintf(
		"By joining, you agree to Datum's Terms of Service (%s) and acknowledge its Privacy Policy (%s).",
		TermsOfServiceURL, PrivacyPolicyURL)
}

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

// The document types the agreement sentences name. Documents of any other type
// need their own agreement, so datumctl never records one for them.
const (
	termsOfServiceType = "TermsOfService"
	privacyPolicyType  = "PrivacyPolicy"
)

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
	// Acknowledged is true for the Privacy Policy, which people acknowledge
	// rather than agree to. The stored record is the same either way.
	Acknowledged bool
}

// currentRevision is the revision in effect of a document that requires
// acceptance.
type currentRevision struct {
	// document is the name of the Document this is a revision of.
	document string
	name     string
	title    string
	// documentType is termsOfServiceType or privacyPolicyType.
	documentType string
	documentRevision
}

// currentRevisions returns the current Terms of Service and Privacy Policy
// revisions that require acceptance, limited to docs. There are none, without
// error, when the agreements API isn't served or no revision is in effect yet.
func (a *API) currentRevisions(ctx context.Context, docs Documents) ([]currentRevision, error) {
	var list struct {
		Items []document `json:"items"`
	}
	if err := a.do(ctx, http.MethodGet, a.userPath(agreementsPath+"/documents"), "", nil, &list); err != nil {
		if IsStatus(err, http.StatusNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("list agreement documents: %w", err)
	}
	var revisions []currentRevision
	for _, doc := range list.Items {
		asked := (docs.Terms && doc.Spec.DocumentType == termsOfServiceType) || (docs.Privacy && doc.Spec.DocumentType == privacyPolicyType)
		if !asked || !doc.Spec.RequiresAcceptance || doc.Status.LatestRevisionRef == nil ||
			(doc.Spec.AppliesTo != nil && len(doc.Spec.AppliesTo.Organizations) > 0) {
			continue
		}
		rev := currentRevision{document: doc.Metadata.Name, name: doc.Status.LatestRevisionRef.Name, title: doc.Spec.Title, documentType: doc.Spec.DocumentType}
		if err := a.do(ctx, http.MethodGet, a.userPath(agreementsPath+"/documentrevisions/"+url.PathEscape(rev.name)), "", nil, &rev.documentRevision); err != nil {
			return nil, fmt.Errorf("get agreement revision %s: %w", rev.name, err)
		}
		revisions = append(revisions, rev)
	}
	return revisions, nil
}

func (a *API) userSubject() subjectRef {
	return subjectRef{APIGroup: userGroup, Kind: "User", Name: a.UserID}
}

// ReadAgreement returns docs with the revisions in effect now. Call it before
// asking, or as the command starts when the person agreed with a flag.
func (a *API) ReadAgreement(ctx context.Context, docs Documents) (Agreement, error) {
	revisions, err := a.currentRevisions(ctx, docs)
	if err != nil {
		return Agreement{}, err
	}
	return Agreement{Documents: docs, revisions: revisions}, nil
}

// NeedsPrivacyAcknowledgement reports whether to ask the signed-in user to
// acknowledge the Privacy Policy: they haven't acknowledged the revision in
// agreement. While no revision is in effect there's no record to check, so it
// returns fallback.
func (a *API) NeedsPrivacyAcknowledgement(ctx context.Context, agreement Agreement, fallback bool) (bool, error) {
	subject, inEffect := a.userSubject(), false
	for _, rev := range agreement.revisions {
		if rev.documentType != privacyPolicyType || !rev.expects(subject) {
			continue
		}
		inEffect = true
		name := acceptanceName(rev.name, subject, a.UserID)
		err := a.do(ctx, http.MethodGet, a.userPath(agreementsPath+"/documentacceptances/"+url.PathEscape(name)), "", nil, nil)
		if IsStatus(err, http.StatusNotFound) {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("check acknowledgement of %s: %w", rev.title, err)
		}
	}
	return !inEffect && fallback, nil
}

// RecordUserTermsAcceptance records that the signed-in user accepted, on their
// own behalf, the documents in agreement that ask for a user's acceptance. It
// needs no organization, so record it before creating or joining one.
//
// It returns the acceptances it recorded, including ones that already existed,
// with a TermsChangedError if a document has a newer revision. It records
// nothing, without error, when the agreements API isn't served or no document
// asks for a user's acceptance.
func (a *API) RecordUserTermsAcceptance(ctx context.Context, agreement Agreement) ([]Acceptance, error) {
	return a.recordTermsAcceptance(ctx, a.userSubject(), agreement)
}

// RecordOrganizationTermsAcceptance records that the signed-in user accepted,
// on organization's behalf, the documents in agreement that ask for an
// organization's acceptance. It needs the organization's owner role, so call
// it once the role has been applied. It returns what RecordUserTermsAcceptance
// does.
func (a *API) RecordOrganizationTermsAcceptance(ctx context.Context, organization string, agreement Agreement) ([]Acceptance, error) {
	return a.recordTermsAcceptance(ctx, subjectRef{APIGroup: orgGroup, Kind: "Organization", Name: organization}, agreement)
}

func (a *API) recordTermsAcceptance(ctx context.Context, subject subjectRef, agreement Agreement) ([]Acceptance, error) {
	revisions, err := a.currentRevisions(ctx, agreement.Documents)
	if err != nil {
		return nil, err
	}
	var recorded []Acceptance
	var changed []string
	for _, rev := range revisions {
		if !rev.expects(subject) {
			continue
		}
		if !agreement.covers(rev) {
			changed = append(changed, rev.title)
			continue
		}
		err := a.createAcceptance(ctx, rev.name, rev.Spec.Version, subject)
		if isOutdatedRevision(err) {
			changed = append(changed, rev.title)
			continue
		}
		if err != nil {
			return recorded, fmt.Errorf("record acceptance of %s: %w", rev.title, err)
		}
		recorded = append(recorded, Acceptance{
			Document: rev.title, Revision: rev.name, Subject: subject.Kind + "/" + subject.Name,
			Acknowledged: rev.documentType == privacyPolicyType,
		})
	}
	if len(changed) > 0 {
		return recorded, &TermsChangedError{Documents: changed}
	}
	return recorded, nil
}

// covers reports whether the person was asked about this exact revision.
func (g Agreement) covers(rev currentRevision) bool {
	for _, asked := range g.revisions {
		if asked.document == rev.document && asked.name == rev.name {
			return true
		}
	}
	return false
}

// isOutdatedRevision reports whether Milo refused an acceptance because a newer
// revision is in effect. It can say so before the document's status names the
// newer one. Of Milo's refusals, only this one calls the revision's name
// invalid: an unknown revision is "not found".
func isOutdatedRevision(err error) bool {
	var refusal *StatusError
	if !errors.As(err, &refusal) || refusal.StatusCode != http.StatusUnprocessableEntity {
		return false
	}
	var status metav1.Status
	if json.Unmarshal([]byte(refusal.Body), &status) != nil || status.Details == nil {
		return false
	}
	for _, cause := range status.Details.Causes {
		if cause.Field == "spec.documentRevisionRef.name" && cause.Type == metav1.CauseTypeFieldValueInvalid {
			return true
		}
	}
	return false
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
			// No contentHash: Milo defines it as the hash of the text the
			// user saw, and datumctl shows a link rather than the text. The
			// server fills it in from the revision.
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
