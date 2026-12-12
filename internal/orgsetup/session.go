package orgsetup

import (
	"context"

	"golang.org/x/oauth2"

	"go.datum.net/datumctl/internal/authutil"
	"go.datum.net/datumctl/internal/datumconfig"
	customerrors "go.datum.net/datumctl/internal/errors"
	"go.datum.net/datumctl/internal/onboarding"
)

// Session is the active datumctl session's API client.
type Session struct {
	*API
	APIHostname string
	TokenSource oauth2.TokenSource
}

// CurrentSession returns a client for the active session (honouring
// --session and DATUM_SESSION).
func CurrentSession(ctx context.Context) (*Session, error) {
	userKey, session, err := authutil.GetUserKeyForCurrentSession()
	if err != nil {
		return nil, customerrors.WrapUserErrorWithHint("You're not signed in.", "Run 'datumctl login' first.", err)
	}
	tknSrc, err := authutil.GetTokenSourceForUser(ctx, userKey)
	if err != nil {
		return nil, err
	}
	userID, err := authutil.GetUserIDFromTokenForUser(userKey)
	if err != nil {
		return nil, err
	}
	apiHostname := ""
	if session != nil && session.Endpoint.Server != "" {
		apiHostname = datumconfig.StripScheme(session.Endpoint.Server)
	} else if apiHostname, err = authutil.GetAPIHostnameForUser(userKey); err != nil {
		return nil, err
	}
	return &Session{
		API:         NewAPI(apiHostname, userID, tknSrc),
		APIHostname: apiHostname,
		TokenSource: tknSrc,
	}, nil
}

// CheckOrg reports what's left before organization is ready.
func (s *Session) CheckOrg(ctx context.Context, orgID, displayName string) (onboarding.Result, error) {
	return onboarding.CheckOrg(ctx, s.APIHostname, s.TokenSource, s.UserID, orgID, displayName)
}
