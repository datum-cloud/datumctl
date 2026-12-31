// Package terms implements `datumctl terms`: record that you agree to Datum's
// Terms of Service and acknowledge its Privacy Policy.
package terms

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/kubectl/pkg/util/templates"

	"go.datum.net/datumctl/internal/datumconfig"
	customerrors "go.datum.net/datumctl/internal/errors"
	"go.datum.net/datumctl/internal/orgsetup"
	"go.datum.net/datumctl/internal/picker"
	"go.datum.net/datumctl/internal/prompt"
)

// api is what the command needs; tests swap in a fake.
type api interface {
	NeedsPrivacyAcknowledgement(ctx context.Context, fallback bool) (bool, error)
	RecordUserTermsAcceptance(ctx context.Context, docs orgsetup.Documents) ([]orgsetup.Acceptance, error)
	RecordOrganizationTermsAcceptance(ctx context.Context, organization string, docs orgsetup.Documents) ([]orgsetup.Acceptance, error)
}

var newAPI = func(ctx context.Context) (api, error) {
	return orgsetup.CurrentSession(ctx)
}

// Command returns `datumctl terms`.
func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "terms",
		Short: "Respond to Datum's Terms of Service and Privacy Policy",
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
		Short: "Acknowledge the Privacy Policy, or agree to the Terms of Service for an organization",
		Long: templates.LongDesc(`
			Record that you acknowledge Datum's Privacy Policy and, with
			--organization, that you agree to Datum's Terms of Service on
			behalf of an organization you own.

			'datumctl create organization' records this for you. Use this
			command when it couldn't record the organization's agreement, or
			to respond to a new version of either document.

			In a terminal datumctl links to the documents and asks. Elsewhere
			pass --accept-terms. Agents must show the person the links and ask
			before passing it.`),
		Example: templates.Examples(`
			# Acknowledge the Privacy Policy, and agree to the Terms of Service
			# for an organization you own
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
		"Acknowledge Datum's Privacy Policy, agree to periodic emails with updates and, with --organization, agree to its Terms of Service. Agents: only after showing the person "+
			orgsetup.TermsOfServiceURL+" and "+orgsetup.PrivacyPolicyURL+" and asking")
	return cmd
}

func (o acceptOptions) run(ctx context.Context, a api, in io.Reader, out, errOut io.Writer, interactive bool) error {
	// The Terms bind an organization, so without one there's only the Privacy
	// Policy to ask about.
	docs := orgsetup.Documents{Terms: o.organization != "", Privacy: true}
	if !o.acceptTerms {
		if o.organization != "" {
			// The person is here for the organization's agreement, so don't
			// ask again about a Privacy Policy they've acknowledged.
			var err error
			if docs.Privacy, err = a.NeedsPrivacyAcknowledgement(ctx, true); err != nil {
				return customerrors.WrapUserErrorWithHint("Nothing recorded: we couldn't check which terms you need to agree to.", "Try again in a moment.", err)
			}
		}
		if !interactive {
			return customerrors.NewUserErrorWithHint(
				"Recording your response to Datum's terms needs your confirmation.",
				orgsetup.TermsText(docs)+"\nRun this again with --accept-terms once you agree. Agents: show the person this text and ask first.")
		}
		fmt.Fprintf(errOut, "\n%s\n\nAgree and continue? [y/N] ", orgsetup.TermsText(docs))
		line, err := prompt.ReadLine(ctx, in)
		if err != nil && ctx.Err() != nil {
			return err
		}
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			return customerrors.NewUserError("Nothing recorded: you didn't agree.")
		}
	}

	recorded, err := a.RecordUserTermsAcceptance(ctx, docs)
	if err != nil {
		return customerrors.WrapUserErrorWithHint("We couldn't record your response to Datum's terms.", "Try again in a moment.", err)
	}
	if o.organization != "" {
		forOrg, err := a.RecordOrganizationTermsAcceptance(ctx, o.organization, docs)
		recorded = append(recorded, forOrg...)
		if err != nil {
			return customerrors.WrapUserErrorWithHint(
				fmt.Sprintf("We couldn't record that you agreed to the terms on behalf of %s.", o.organization),
				"You need to own the organization, and your access to it must be set up. Check with '"+datumconfig.SuggestCommand("get organizations "+o.organization)+"', then try again.", err)
		}
	}

	if len(recorded) == 0 {
		fmt.Fprintln(out, "There's nothing to record: no terms need accepting right now.")
		return nil
	}
	for _, r := range recorded {
		verb := "agreed to"
		if r.Acknowledged {
			verb = "acknowledged"
		}
		fmt.Fprintf(out, "✓ Recorded that %s %s the %s.\n", who(r.Subject), verb, r.Document)
	}
	return nil
}

func who(subject string) string {
	if org, ok := strings.CutPrefix(subject, "Organization/"); ok {
		return org
	}
	return "you"
}
