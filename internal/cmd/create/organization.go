package create

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/cli-runtime/pkg/printers"
	"k8s.io/kubectl/pkg/util/templates"

	"go.datum.net/datumctl/internal/datumconfig"
	customerrors "go.datum.net/datumctl/internal/errors"
	"go.datum.net/datumctl/internal/onboarding"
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

type organizationOptions struct {
	contactFile string
	contact     orgsetup.Contact
	acceptTerms bool
	dryRun      bool
	output      string
}

// NewCmdCreateOrganization returns `datumctl create organization`.
func NewCmdCreateOrganization(ioStreams genericiooptions.IOStreams) *cobra.Command {
	o := &organizationOptions{}
	cmd := &cobra.Command{
		Use:     "organization [DISPLAY_NAME]",
		Aliases: []string{"org"},
		Short:   "Create an organization, with you as its owner",
		Long: templates.LongDesc(`
			Create a Datum Cloud organization, with you as its owner.

			The organization needs contact details: a contact name and email,
			an optional business name, and a full postal address (street, city,
			postal code and country, plus state or region where the country
			uses one). Datum sets up the organization's billing account from
			them. Give them as flags, in a JSON or YAML file with --contact-file,
			or both: flags override the file.

			The display name defaults to the business name, or else the
			contact's name.

			Creating an organization means agreeing to Datum's Terms of Service
			on its behalf, every time. You also acknowledge Datum's Privacy
			Policy, unless you already have. In a terminal datumctl links to
			them and asks. Elsewhere pass --accept-terms. Agents must show the
			person the links and ask before passing it, for each organization.
			A dry run doesn't ask.

			New accounts get a quick security check first, as in the portal:
			the command waits for it, and stops if the account is under review
			or suspended. It then waits until you have access to the new
			organization and says what's left before it's ready to use.

			Except for a dry run, exit status 0 means the organization was
			created. If your agreement to the Terms of Service couldn't be
			recorded for it, the command still exits 0, unless you interrupt it,
			and prints a warning with the 'datumctl terms accept' command that
			finishes. That command asks you about the version in effect when
			you run it. Scripts must not add --accept-terms to it unless the
			person has seen that version and agreed.

			Don't run create again to finish: each run makes another
			organization. After any other exit status, read the message before
			you retry. It says so if an organization was or may have been
			created.`),
		Example: templates.Examples(`
			# Create an organization from flags
			datumctl create organization "Acme Labs" \
			  --contact-name "Alex Smith" --contact-email alex@acme.example \
			  --address-line1 "1 Main St" --city Austin --region TX \
			  --postal-code 78701 --country US

			# Create one from a contact file, agreeing to the terms
			datumctl create organization "Acme Labs" --contact-file contact.json --accept-terms

			# contact.json
			{"name": "Alex Smith", "email": "alex@acme.example", "businessName": "Acme Labs",
			 "address": {"line1": "1 Main St", "city": "Austin", "region": "TX",
			             "postalCode": "78701", "country": "US"}}

			# Check the details without creating anything
			datumctl create organization --contact-file contact.json --dry-run`),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			displayName := ""
			if len(args) == 1 {
				displayName = args[0]
			}
			session, err := orgsetup.CurrentSession(cmd.Context())
			if err != nil {
				return err
			}
			return o.run(cmd.Context(), session, session.CheckOrg, displayName, ioStreams, picker.IsTerminal())
		},
	}

	f := cmd.Flags()
	f.StringVar(&o.contactFile, "contact-file", "", "JSON or YAML file with the contact details (name, email, businessName, address)")
	f.StringVar(&o.contact.Name, "contact-name", "", "Contact's full name")
	f.StringVar(&o.contact.Email, "contact-email", "", "Contact's email address")
	f.StringVar(&o.contact.BusinessName, "business-name", "", "Legal business name, if the organization is a business")
	f.StringVar(&o.contact.Address.Line1, "address-line1", "", "Street address")
	f.StringVar(&o.contact.Address.Line2, "address-line2", "", "Apartment, suite or unit")
	f.StringVar(&o.contact.Address.City, "city", "", "City or town")
	f.StringVar(&o.contact.Address.Region, "region", "", "State, province or region (required in countries that use one, such as US and CA)")
	f.StringVar(&o.contact.Address.PostalCode, "postal-code", "", "Postal or ZIP code")
	f.StringVar(&o.contact.Address.Country, "country", "", "Two-letter country code, such as US or GB")
	f.BoolVar(&o.acceptTerms, "accept-terms", false,
		"Agree to Datum's Terms of Service and to periodic emails with updates, and acknowledge its Privacy Policy. Agents: only after showing the person "+orgsetup.TermsOfServiceURL+" and "+orgsetup.PrivacyPolicyURL+" and asking")
	f.BoolVar(&o.dryRun, "dry-run", false, "Check the request with the server without creating anything")
	f.StringVarP(&o.output, "output", "o", "", "Output format: json, yaml or name")
	return cmd
}

// statusChecker reports what's left before an organization is ready.
type statusChecker func(ctx context.Context, orgID, displayName string) (onboarding.Result, error)

// organizationAPI is what run needs from orgsetup.API; tests swap in a fake.
type organizationAPI interface {
	Memberships(ctx context.Context) ([]resourcemanagerv1alpha1.OrganizationMembership, error)
	CreateOrganization(ctx context.Context, displayName string, contact orgsetup.Contact, dryRun bool) (*resourcemanagerv1alpha1.Organization, error)
	SaveCountry(ctx context.Context, country string) error
	WaitForRoles(ctx context.Context, organization string, timeout, interval time.Duration) error
	ReadAgreement(ctx context.Context, docs orgsetup.Documents) (orgsetup.Agreement, error)
	NeedsPrivacyAcknowledgement(ctx context.Context, agreement orgsetup.Agreement, fallback bool) (bool, error)
	RecordUserTermsAcceptance(ctx context.Context, agreement orgsetup.Agreement) ([]orgsetup.Acceptance, error)
	RecordOrganizationTermsAcceptance(ctx context.Context, organization string, agreement orgsetup.Agreement) ([]orgsetup.Acceptance, error)
	orgsetup.AccountReader
}

func (o *organizationOptions) run(ctx context.Context, api organizationAPI, check statusChecker, displayName string, streams genericiooptions.IOStreams, interactive bool) error {
	switch o.output {
	case "", "json", "yaml", "name":
	default:
		return customerrors.NewUserError(fmt.Sprintf("output format %q isn't supported here; use json, yaml or name", o.output))
	}

	contact := orgsetup.Contact{}
	if o.contactFile != "" {
		fromFile, err := orgsetup.LoadContactFile(o.contactFile)
		if err != nil {
			return customerrors.WrapUserError("We couldn't read the contact file.", err)
		}
		contact = fromFile
	}
	contact = contact.Merge(o.contact).Normalize()
	if problems := contact.Problems(); len(problems) > 0 {
		return customerrors.NewUserErrorWithHint(
			"The organization's contact details aren't complete:\n  "+strings.Join(problems, "\n  "),
			"Datum sets up the organization's billing account from these details. Pass them as flags or in --contact-file.",
		)
	}
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		displayName = contact.DisplayName()
	}

	// The Terms of Service bind the organization, so every new one needs its
	// own agreement. The Privacy Policy is the person's own, so they're asked
	// only until they've acknowledged it. A dry run creates nothing to agree
	// for. --accept-terms covers both documents, as they are when the command
	// starts: the account check can take minutes. If reading them fails, say so
	// only after that check, because an account that can't go on matters more.
	docs := orgsetup.Documents{Terms: true, Privacy: true}
	var agreement orgsetup.Agreement
	var agreementErr error
	if o.acceptTerms && !o.dryRun {
		agreement, agreementErr = api.ReadAgreement(ctx, docs)
	}

	if !o.dryRun {
		// The portal keeps anyone whose account is still being checked,
		// under review or suspended on its verifying page, and Milo
		// doesn't stop them, so datumctl checks before every create.
		if _, err := orgsetup.WaitForAccount(ctx, api, streams.ErrOut, accountTimeout, accountInterval); err != nil {
			return err
		}
	}

	memberships, err := api.Memberships(ctx)
	if err != nil {
		return customerrors.WrapUserErrorWithHint("We couldn't list your organizations.", "Try again in a moment.", err)
	}
	firstOrg := len(memberships) == 0
	if !o.acceptTerms && !o.dryRun {
		agreement, agreementErr = api.ReadAgreement(ctx, docs)
		if agreementErr == nil {
			// Before a Privacy Policy revision is in effect nothing records
			// who has seen it, so ask with the first organization only.
			agreement.Privacy, agreementErr = api.NeedsPrivacyAcknowledgement(ctx, agreement, firstOrg)
		}
	}
	if agreementErr != nil {
		return customerrors.WrapUserErrorWithHint(
			"No organization created: we couldn't check which terms you need to agree to.",
			"Try again in a moment.", agreementErr)
	}
	if !o.acceptTerms && !o.dryRun {
		if !interactive || o.output != "" {
			return customerrors.NewUserErrorWithHint(
				"Creating an organization means agreeing to Datum's terms.",
				orgsetup.TermsText(agreement.Documents)+"\nRun this again with --accept-terms once you agree. Agents: show the person this text and ask first.",
			)
		}
		agreed, err := confirmTerms(ctx, streams.In, streams.ErrOut, agreement.Documents)
		if err != nil {
			return err
		}
		if !agreed {
			return customerrors.NewUserError("No organization created: you need to agree to the terms first.")
		}
	}

	if !o.dryRun {
		// Record the person's own part first: it needs no organization, so
		// if it fails nothing has been created.
		if _, err := api.RecordUserTermsAcceptance(ctx, agreement); err != nil {
			var changed *orgsetup.TermsChangedError
			if errors.As(err, &changed) {
				return customerrors.WrapUserErrorWithHint(
					fmt.Sprintf("No organization created: %v.", changed),
					fmt.Sprintf("To be asked about the new version, run:\n  %s\nThen run this again.", datumconfig.SuggestCommand("terms", "accept")), err)
			}
			return customerrors.WrapUserErrorWithHint(
				"No organization created: we couldn't record your response to Datum's terms.",
				"Try again in a moment.", err)
		}
	}

	org, err := api.CreateOrganization(ctx, displayName, contact, o.dryRun)
	if errors.Is(err, orgsetup.ErrCreateOutcomeUnknown) {
		reason := "the server's answer didn't arrive."
		var status *orgsetup.StatusError
		if errors.As(err, &status) {
			reason = fmt.Sprintf("the server returned an error (HTTP %d).", status.StatusCode)
			if detail := status.APIMessage(); detail != "" {
				reason = fmt.Sprintf("the server returned an error (HTTP %d): %s", status.StatusCode, detail)
			}
		}
		message := fmt.Sprintf("We don't know if organization %q was created, because %s", displayName, reason)
		// The list shows memberships, and Milo adds the owner's only after it
		// has stored the organization.
		hint := fmt.Sprintf("Don't create it again until you know, or you may end up with two. Look for it with:\n  %s\n"+
			"If it isn't listed, that doesn't prove it wasn't created: it's listed only once you've been added to it. "+
			"Wait at least %d seconds, as long as datumctl waits for access to a new organization, and look again. "+
			"If it still isn't listed, check with support@datum.net before you create it again.\n"+
			"If it's listed, finish with its ID:\n  %s",
			datumconfig.SuggestCommand("get", "organizations"), int(rolesTimeout.Seconds()),
			datumconfig.SuggestCommand("terms", "accept", "--organization", "ORGANIZATION"))
		if ctx.Err() != nil {
			// An interrupt exits with only "Aborted.", so say it here.
			fmt.Fprintf(streams.ErrOut, "\nWarning: %s\n%s\n", message, hint)
			return ctx.Err()
		}
		return customerrors.WrapUserErrorWithHint(message, hint, err)
	}
	if err != nil {
		return customerrors.WrapUserError("We couldn't create the organization: "+err.Error(), err)
	}
	if o.dryRun {
		if o.output != "" {
			return printOrganization(streams.Out, org, o.output)
		}
		fmt.Fprintf(streams.Out, "The server accepted organization %q. Nothing was created (dry run).\n", displayName)
		return nil
	}
	orgID := org.Name

	if firstOrg {
		if err := api.SaveCountry(ctx, contact.Address.Country); err != nil {
			fmt.Fprintf(streams.ErrOut, "Warning: we couldn't save your country: %v\n", err)
		}
	}

	if o.output == "" {
		fmt.Fprintf(streams.ErrOut, "Setting up your access to %s...\n", orgID)
	}
	rolesErr := api.WaitForRoles(ctx, orgID, rolesTimeout, rolesInterval)

	// Agreeing on the organization's behalf needs its owner role. The
	// organization exists by now, so if this fails say how to finish rather
	// than leave the person to create a second one.
	// The command leaves out --accept-terms, so the person is asked about
	// whichever version is in effect when they run it.
	finish := datumconfig.SuggestCommand("terms", "accept", "--organization", orgID)
	// The organization belongs to the session that created it.
	inspect := datumconfig.SuggestCommand("get", "organizations", orgID)
	switch {
	case errors.Is(rolesErr, orgsetup.ErrRolesTimeout):
		fmt.Fprintf(streams.ErrOut, "Warning: %s (%s) was created, but your agreement to the Terms of Service isn't recorded for it yet, because your access isn't ready.\nTo finish, wait a minute and run:\n  %s\n", displayName, orgID, finish)
	case rolesErr != nil:
		fmt.Fprintf(streams.ErrOut, "Warning: %s (%s) was created, but setup stopped before your agreement to the Terms of Service was recorded for it.\nTo finish, run:\n  %s\n", displayName, orgID, finish)
		return rolesErr
	default:
		_, err := api.RecordOrganizationTermsAcceptance(ctx, orgID, agreement)
		var changed *orgsetup.TermsChangedError
		if errors.As(err, &changed) {
			fmt.Fprintf(streams.ErrOut, "Warning: %s (%s) was created, but %v. Your agreement isn't recorded for the organization yet.\nTo be asked about the new version and finish, run:\n  %s\n", displayName, orgID, changed, finish)
		} else if err != nil {
			fmt.Fprintf(streams.ErrOut, "Warning: %s (%s) was created, but we couldn't record your agreement to the Terms of Service for it: %v\nTo finish, run:\n  %s\n", displayName, orgID, err, finish)
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}

	if o.output != "" {
		return printOrganization(streams.Out, org, o.output)
	}

	fmt.Fprintf(streams.Out, "✓ Created organization %s (%s).\n", displayName, orgID)
	if rolesErr != nil {
		fmt.Fprintf(streams.Out, "Your access is still being set up. Check in a minute with:\n  %s\n", inspect)
		return nil
	}
	result, err := check(ctx, orgID, displayName)
	if err != nil {
		fmt.Fprintf(streams.Out, "Check whether it's ready with:\n  %s\n", inspect)
		return nil
	}
	fmt.Fprintln(streams.Out, nextStep(result))
	return nil
}

// confirmTerms shows what the person agrees to and reads a y/N answer. It returns
// an error only when interrupted.
func confirmTerms(ctx context.Context, in io.Reader, out io.Writer, docs orgsetup.Documents) (bool, error) {
	fmt.Fprintf(out, "\n%s\n\nAgree and continue? [y/N] ", orgsetup.TermsText(docs))
	line, err := prompt.ReadLine(ctx, in)
	if err != nil && ctx.Err() != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// nextStep says what's left before the organization can be used.
func nextStep(r onboarding.Result) string {
	switch {
	case r.State == onboarding.Complete:
		return fmt.Sprintf("It's ready. Switch to it with:\n  %s", datumconfig.SuggestUseContext(r.OrgID))
	case r.Reason == resourcemanagerv1alpha1.OrganizationOnboardingCompleteReasonBillingAccountMissing:
		return fmt.Sprintf("Its billing account isn't ready yet. Check again with:\n  %s\nOr finish setup in the portal: %s", datumconfig.SuggestCommand("get", "organizations", r.OrgID), r.ActionURL)
	case r.Reason == resourcemanagerv1alpha1.OrganizationOnboardingCompleteReasonPaymentMethodNotReady:
		return fmt.Sprintf("Next, add a payment method in the portal: %s", r.ActionURL)
	default:
		return fmt.Sprintf("It still needs setup (%s). Finish in the portal: %s", onboarding.ColumnLabel(r), r.ActionURL)
	}
}

func printOrganization(w io.Writer, org *resourcemanagerv1alpha1.Organization, output string) error {
	switch output {
	case "name":
		_, err := fmt.Fprintf(w, "organization/%s\n", org.Name)
		return err
	case "yaml":
		return (&printers.YAMLPrinter{}).PrintObj(org, w)
	default:
		return (&printers.JSONPrinter{}).PrintObj(org, w)
	}
}
