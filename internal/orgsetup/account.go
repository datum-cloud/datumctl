package orgsetup

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	customerrors "go.datum.net/datumctl/internal/errors"
)

// The cloud portal's account check messages.
const (
	verifyingTitle  = "Verifying your account"
	verifyingDetail = "We're running a quick security check. This usually takes less than 30 seconds."

	underReviewTitle  = "Your account is under review."
	underReviewDetail = "Our team is reviewing your account. You'll receive an email when the review is complete."

	suspendedTitle  = "Your account has been suspended."
	suspendedDetail = "If you believe this is an error, please contact support@datum.net."
)

// AccountState is where a new account is in Datum's security check.
type AccountState int

const (
	// AccountChecking means the check is still running.
	AccountChecking AccountState = iota
	// AccountApproved means the account can set up organizations.
	AccountApproved
	// AccountUnderReview means staff are reviewing the account.
	AccountUnderReview
	// AccountSuspended means the account can't be used.
	AccountSuspended
)

// Account is the signed-in user's account check status and email address.
type Account struct {
	State AccountState
	Email string
}

// Account reads the signed-in user's account check status, the same fields
// the portal reads. Right after sign-up the user can be unreadable while
// permissions propagate, so a 403 or 404 counts as still checking.
func (a *API) Account(ctx context.Context) (Account, error) {
	var user iamv1alpha1.User
	u := fmt.Sprintf("%s/apis/iam.miloapis.com/v1alpha1/users/%s", a.Server, url.PathEscape(a.UserID))
	if err := a.do(ctx, http.MethodGet, u, "", nil, &user); err != nil {
		if IsStatus(err, http.StatusForbidden, http.StatusNotFound) {
			return Account{State: AccountChecking}, nil
		}
		return Account{}, fmt.Errorf("read your account: %w", err)
	}
	return Account{State: accountState(&user), Email: user.Spec.Email}, nil
}

func accountState(user *iamv1alpha1.User) AccountState {
	switch {
	case user.Status.PlatformAccess == iamv1alpha1.PlatformAccessStateSuspended,
		user.Status.State == iamv1alpha1.UserStateInactive:
		return AccountSuspended
	case user.Status.PlatformAccess == iamv1alpha1.PlatformAccessStateApproved:
		return AccountApproved
	case user.Status.PlatformAccess == iamv1alpha1.PlatformAccessStateRejected:
		return AccountUnderReview
	default:
		return AccountChecking
	}
}

// AccountWaitTimeout is how long WaitForAccount waits for the check before
// giving up. The check usually takes seconds.
const AccountWaitTimeout = 5 * time.Minute

// AccountReader reads the signed-in user's account check status.
type AccountReader interface {
	Account(ctx context.Context) (Account, error)
}

// WaitForAccount waits for the account check to finish. See WaitForAccount.
func (a *API) WaitForAccount(ctx context.Context, out io.Writer, timeout, interval time.Duration) (Account, error) {
	return WaitForAccount(ctx, a, out, timeout, interval)
}

// WaitForAccount waits for the account check to finish, telling the person
// what's happening in the portal's words. It returns the approved account, or
// a user error when the account is under review or suspended: the agent should
// tell the person and not retry. The portal holds people on its verifying page
// until then and Milo doesn't, so run it before anything that creates or joins
// an organization.
func WaitForAccount(ctx context.Context, r AccountReader, out io.Writer, timeout, interval time.Duration) (Account, error) {
	deadline := time.Now().Add(timeout)
	told := false
	for {
		acct, err := r.Account(ctx)
		if err != nil {
			return Account{}, err
		}
		switch acct.State {
		case AccountApproved:
			return acct, nil
		case AccountUnderReview:
			return acct, customerrors.NewUserErrorWithHint(underReviewTitle+" "+underReviewDetail,
				"There's nothing to do until then. Don't retry.")
		case AccountSuspended:
			return acct, customerrors.NewUserError(suspendedTitle + " " + suspendedDetail)
		}
		if !told {
			fmt.Fprintf(out, "%s. %s\n", verifyingTitle, verifyingDetail)
			told = true
		}
		if time.Now().After(deadline) {
			return acct, customerrors.NewUserErrorWithHint("Your account check is taking longer than usual.",
				"Try again in a few minutes, or contact support@datum.net.")
		}
		select {
		case <-ctx.Done():
			return acct, ctx.Err()
		case <-time.After(interval):
		}
	}
}
