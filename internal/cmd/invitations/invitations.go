// Package invitations implements `datumctl invitations`: list, accept and
// decline invitations to join organizations.
package invitations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"
	"k8s.io/kubectl/pkg/util/templates"

	"go.datum.net/datumctl/internal/datumconfig"
	customerrors "go.datum.net/datumctl/internal/errors"
	"go.datum.net/datumctl/internal/orgsetup"
	"go.datum.net/datumctl/internal/picker"
	"go.datum.net/datumctl/internal/prompt"
)

const (
	rolesTimeout  = 90 * time.Second
	rolesInterval = 500 * time.Millisecond
)

// How long to wait for the account check, and how often to re-read it (as the
// portal's verifying page does). Tests shorten them.
var (
	accountTimeout  = orgsetup.AccountWaitTimeout
	accountInterval = 4 * time.Second
)

// api is what the commands need; tests swap in a fake.
type api interface {
	orgsetup.AccountReader
	Invitations(ctx context.Context, email string, now time.Time) ([]orgsetup.Invitation, error)
	RespondToInvitation(ctx context.Context, inv orgsetup.Invitation, accept bool) error
	Memberships(ctx context.Context) ([]resourcemanagerv1alpha1.OrganizationMembership, error)
	WaitForRoles(ctx context.Context, organization string, timeout, interval time.Duration) error
	ReadAgreement(ctx context.Context, docs orgsetup.Documents) (orgsetup.Agreement, error)
	NeedsPrivacyAcknowledgement(ctx context.Context, agreement orgsetup.Agreement, fallback bool) (bool, error)
	RecordUserTermsAcceptance(ctx context.Context, agreement orgsetup.Agreement) ([]orgsetup.Acceptance, error)
}

var newAPI = func(ctx context.Context) (api, error) {
	return orgsetup.CurrentSession(ctx)
}

// Command returns `datumctl invitations`.
func Command() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:     "invitations",
		Aliases: []string{"invitation", "invites"},
		Short:   "List and answer invitations to join organizations",
		Long: templates.LongDesc(`
			List the organizations you can join: invitations sent to your email
			address, and organizations that let anyone at your email domain
			join. Accept one to join that organization, or decline it.

			Joining an organization that's already set up means you can use it
			straight away, without setting up billing.

			As in the portal, new accounts get a quick security check before
			they can join: accept waits for it, and stops if the account is
			under review or suspended.`),
		Example: templates.Examples(`
			# List what you can join
			datumctl invitations

			# Join an organization
			datumctl invitations accept org-abc12

			# Decline an invitation
			datumctl invitations decline org-abc12`),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := newAPI(cmd.Context())
			if err != nil {
				return err
			}
			return runList(cmd.Context(), a, cmd.OutOrStdout(), output)
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format: json")
	cmd.AddCommand(listCommand(), respondCommand(true), respondCommand(false))
	return cmd
}

func listCommand() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the organizations you can join",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := newAPI(cmd.Context())
			if err != nil {
				return err
			}
			return runList(cmd.Context(), a, cmd.OutOrStdout(), output)
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format: json")
	return cmd
}

func respondCommand(accept bool) *cobra.Command {
	var acceptTerms bool
	use, short := "decline ORGANIZATION", "Decline an invitation to join an organization"
	if accept {
		use, short = "accept ORGANIZATION", "Join an organization you're invited to"
	}
	long := short + `.

			ORGANIZATION is the organization's ID from 'datumctl invitations', or
			the invitation's name.`
	if accept {
		long += `

			Joining means acknowledging Datum's Privacy Policy, unless you
			already have. In a terminal datumctl links to it and asks. Elsewhere
			pass --accept-terms. Agents must show the person the link and ask
			before passing it.

			You aren't asked about Datum's Terms of Service: the organization's
			owner agrees to those.

			datumctl records only the version in effect when it asks you, or
			when the command starts if you pass --accept-terms. If a newer
			version takes effect before your answer is recorded, you don't join,
			and the command says how to respond to it.`
	}
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Long:  templates.LongDesc(long),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAPI(cmd.Context())
			if err != nil {
				return err
			}
			r := responder{api: a, in: cmd.InOrStdin(), out: cmd.OutOrStdout(), errOut: cmd.ErrOrStderr(),
				interactive: picker.IsTerminal(), acceptTerms: acceptTerms}
			if accept {
				return r.accept(cmd.Context(), args[0])
			}
			return r.decline(cmd.Context(), args[0])
		},
	}
	if accept {
		cmd.Flags().BoolVar(&acceptTerms, "accept-terms", false,
			"Acknowledge Datum's Privacy Policy, needed to join unless you already have. Agents: only after showing the person "+
				orgsetup.PrivacyPolicyURL+" and asking")
	}
	return cmd
}

func runList(ctx context.Context, a api, out io.Writer, output string) error {
	if output != "" && output != "json" {
		return customerrors.NewUserError(fmt.Sprintf("output format %q isn't supported here; use json", output))
	}
	invs, err := pending(ctx, a)
	if err != nil {
		return err
	}
	if output == "json" {
		if invs == nil {
			invs = []orgsetup.Invitation{}
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(invs)
	}
	if len(invs) == 0 {
		fmt.Fprintln(out, "You have no invitations to join an organization.")
		return nil
	}
	fmt.Fprintln(out, "You can join:")
	for _, inv := range invs {
		fmt.Fprintf(out, "  %s\n", inv.Describe())
	}
	fmt.Fprintf(out, "\nJoin one with:\n  %s\nOr decline it with:\n  %s\n",
		datumconfig.SuggestCommand("invitations", "accept", "ORGANIZATION"),
		datumconfig.SuggestCommand("invitations", "decline", "ORGANIZATION"))
	return nil
}

func pending(ctx context.Context, a api) ([]orgsetup.Invitation, error) {
	acct, err := a.Account(ctx)
	if err != nil {
		return nil, err
	}
	return invitationsFor(ctx, a, acct.Email)
}

func invitationsFor(ctx context.Context, a api, email string) ([]orgsetup.Invitation, error) {
	if email == "" {
		return nil, customerrors.NewUserErrorWithHint("We couldn't read your account yet.", "Try again in a moment.")
	}
	invs, err := a.Invitations(ctx, email, time.Now())
	if err != nil {
		return nil, customerrors.WrapUserErrorWithHint("We couldn't list your invitations.", "Try again in a moment.", err)
	}
	return invs, nil
}

type responder struct {
	api         api
	in          io.Reader
	out, errOut io.Writer
	interactive bool
	acceptTerms bool
}

func (r responder) find(ctx context.Context, email, ref string) (orgsetup.Invitation, error) {
	invs, err := invitationsFor(ctx, r.api, email)
	if err != nil {
		return orgsetup.Invitation{}, err
	}
	inv, ok := orgsetup.FindInvitation(invs, ref)
	if !ok {
		return orgsetup.Invitation{}, customerrors.NewUserErrorWithHint(
			fmt.Sprintf("You have no pending invitation to %q.", ref),
			"See what you can join with:\n  "+datumconfig.SuggestCommand("invitations"))
	}
	return inv, nil
}

func (r responder) accept(ctx context.Context, ref string) error {
	// Someone joining is asked only about the Privacy Policy: the
	// organization's owner agreed to the Terms of Service. --accept-terms covers
	// the policy as it is when the command starts: the account check can take
	// minutes. If reading it fails, say so only after that check, because an
	// account that can't go on matters more.
	docs := orgsetup.Documents{Privacy: true}
	var agreement orgsetup.Agreement
	var agreementErr error
	if r.acceptTerms {
		agreement, agreementErr = r.api.ReadAgreement(ctx, docs)
	}

	// The portal's verifying page sits in front of its join page too, and
	// Milo doesn't stop anyone whose account is still being checked, under
	// review or suspended from joining, so datumctl checks first.
	acct, err := orgsetup.WaitForAccount(ctx, r.api, r.errOut, accountTimeout, accountInterval)
	if err != nil {
		return err
	}
	inv, err := r.find(ctx, acct.Email, ref)
	if err != nil {
		return err
	}
	if !r.acceptTerms {
		memberships, err := r.api.Memberships(ctx)
		if err != nil {
			return customerrors.WrapUserErrorWithHint("We couldn't list your organizations.", "Try again in a moment.", err)
		}
		agreement, agreementErr = r.api.ReadAgreement(ctx, docs)
		if agreementErr == nil {
			// As when creating one: before a Privacy Policy revision is in
			// effect nothing records who has seen it, so ask with the first
			// organization only.
			agreement.Privacy, agreementErr = r.api.NeedsPrivacyAcknowledgement(ctx, agreement, len(memberships) == 0)
		}
	}
	if agreementErr != nil {
		return customerrors.WrapUserErrorWithHint("Not joined: we couldn't check whether you've acknowledged Datum's Privacy Policy.",
			"Try again in a moment.", agreementErr)
	}
	if agreement.Privacy && !r.acceptTerms {
		if !r.interactive {
			return customerrors.NewUserErrorWithHint(
				"Joining an organization means acknowledging Datum's Privacy Policy.",
				orgsetup.JoinText()+"\nRun this again with --accept-terms once you acknowledge it. Agents: show the person this text and ask first.")
		}
		fmt.Fprintf(r.errOut, "\n%s\n\nJoin %s? [y/N] ", orgsetup.JoinText(), inv.OrganizationName)
		line, err := prompt.ReadLine(ctx, r.in)
		if err != nil && ctx.Err() != nil {
			return err
		}
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return customerrors.NewUserError("Not joined: you need to acknowledge the Privacy Policy first.")
		}
	}

	if agreement.Privacy {
		// Record it before joining, so that nobody joins without it.
		if _, err := r.api.RecordUserTermsAcceptance(ctx, agreement); err != nil {
			var changed *orgsetup.TermsChangedError
			if errors.As(err, &changed) {
				return customerrors.WrapUserErrorWithHint(fmt.Sprintf("Not joined: %v.", changed),
					fmt.Sprintf("To be asked about the new version, run:\n  %s", datumconfig.SuggestCommand("invitations", "accept", ref)), err)
			}
			return customerrors.WrapUserErrorWithHint("Not joined: we couldn't record that you acknowledged Datum's Privacy Policy.",
				"Try again in a moment.", err)
		}
	}

	if err := r.api.RespondToInvitation(ctx, inv, true); err != nil {
		return customerrors.WrapUserError("We couldn't accept the invitation: "+err.Error(), err)
	}

	fmt.Fprintf(r.errOut, "Setting up your access to %s...\n", inv.Organization)
	err = r.api.WaitForRoles(ctx, inv.Organization, rolesTimeout, rolesInterval)
	switch {
	case errors.Is(err, orgsetup.ErrRolesTimeout):
		fmt.Fprintf(r.out, "✓ Joined %s (%s). Your access is still being set up; check in a minute with:\n  %s\n",
			inv.OrganizationName, inv.Organization, datumconfig.SuggestCommand("get", "organizations", inv.Organization))
		return nil
	case err != nil:
		return err
	}
	fmt.Fprintf(r.out, "✓ Joined %s (%s). Switch to it with:\n  %s\n", inv.OrganizationName, inv.Organization, datumconfig.SuggestUseContext(inv.Organization))
	return nil
}

func (r responder) decline(ctx context.Context, ref string) error {
	acct, err := r.api.Account(ctx)
	if err != nil {
		return err
	}
	inv, err := r.find(ctx, acct.Email, ref)
	if err != nil {
		return err
	}
	if err := r.api.RespondToInvitation(ctx, inv, false); err != nil {
		return customerrors.WrapUserError("We couldn't decline the invitation: "+err.Error(), err)
	}
	fmt.Fprintf(r.out, "Declined the invitation to %s (%s).\n", inv.OrganizationName, inv.Organization)
	return nil
}
