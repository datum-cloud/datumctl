// Package terms implements `datumctl terms`: record that you agree to Datum's
// Terms of Service and Privacy Policy.
package terms

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/kubectl/pkg/util/templates"

	customerrors "go.datum.net/datumctl/internal/errors"
	"go.datum.net/datumctl/internal/orgsetup"
	"go.datum.net/datumctl/internal/picker"
)

// api is what the command needs; tests swap in a fake.
type api interface {
	RecordUserTermsAcceptance(ctx context.Context) ([]orgsetup.Acceptance, error)
	RecordOrganizationTermsAcceptance(ctx context.Context, organization string) ([]orgsetup.Acceptance, error)
}

var newAPI = func(ctx context.Context) (api, error) {
	return orgsetup.CurrentSession(ctx)
}

// Command returns `datumctl terms`.
func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "terms",
		Short: "Agree to Datum's Terms of Service and Privacy Policy",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(acceptCommand())
	return cmd
}

type acceptOptions struct {
	organization string
	acceptTerms  bool
}

func acceptCommand() *cobra.Command {
	o := acceptOptions{}
	cmd := &cobra.Command{
		Use:   "accept",
		Short: "Record that you agree to Datum's Terms of Service and Privacy Policy",
		Long: templates.LongDesc(`
			Record that you agree to Datum's Terms of Service and Privacy
			Policy, for yourself and, with --organization, on behalf of an
			organization you own.

			'datumctl create organization' records this for you. Use this
			command when it couldn't record the organization's agreement, or
			to agree to a new version of the terms.

			In a terminal datumctl shows the terms and asks. Elsewhere pass
			--accept-terms. Agents must show the person the terms and ask
			before passing it.`),
		Example: templates.Examples(`
			# Agree for yourself and for an organization you own
			datumctl terms accept --organization org-abc12`),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := newAPI(cmd.Context())
			if err != nil {
				return err
			}
			return o.run(cmd.Context(), a, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(), picker.IsTerminal())
		},
	}
	cmd.Flags().StringVar(&o.organization, "organization", "", "Also agree on behalf of this organization, which you must own")
	cmd.Flags().BoolVar(&o.acceptTerms, "accept-terms", false,
		"Agree to Datum's Terms of Service and Privacy Policy. Agents: only after showing the person "+
			orgsetup.TermsOfServiceURL+" and "+orgsetup.PrivacyPolicyURL+" and asking")
	return cmd
}

func (o acceptOptions) run(ctx context.Context, a api, in io.Reader, out, errOut io.Writer, interactive bool) error {
	if !o.acceptTerms {
		if !interactive {
			return customerrors.NewUserErrorWithHint(
				"Agreeing to Datum's terms needs your confirmation.",
				orgsetup.TermsText+"\nRun this again with --accept-terms once you agree. Agents: show the person this text and ask first.")
		}
		fmt.Fprintf(errOut, "\n%s\n\nAgree? [y/N] ", orgsetup.TermsText)
		line, _ := bufio.NewReader(in).ReadString('\n')
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			return customerrors.NewUserError("Nothing recorded: you didn't agree.")
		}
	}

	recorded, err := a.RecordUserTermsAcceptance(ctx)
	if err != nil {
		return customerrors.WrapUserErrorWithHint("We couldn't record that you agreed to the terms.", "Try again in a moment.", err)
	}
	if o.organization != "" {
		forOrg, err := a.RecordOrganizationTermsAcceptance(ctx, o.organization)
		recorded = append(recorded, forOrg...)
		if err != nil {
			return customerrors.WrapUserErrorWithHint(
				fmt.Sprintf("We couldn't record that you agreed to the terms on behalf of %s.", o.organization),
				"You need to own the organization, and your access to it must be set up. Check with 'datumctl get organizations "+o.organization+"', then try again.", err)
		}
	}

	if len(recorded) == 0 {
		fmt.Fprintln(out, "There's nothing to record: no terms need accepting right now.")
		return nil
	}
	for _, r := range recorded {
		fmt.Fprintf(out, "✓ Recorded that %s agreed to the %s.\n", who(r.Subject), r.Document)
	}
	return nil
}

func who(subject string) string {
	if org, ok := strings.CutPrefix(subject, "Organization/"); ok {
		return org
	}
	return "you"
}
