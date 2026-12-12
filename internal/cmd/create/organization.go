package create

import (
	"bufio"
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

	customerrors "go.datum.net/datumctl/internal/errors"
	"go.datum.net/datumctl/internal/onboarding"
	"go.datum.net/datumctl/internal/orgsetup"
	"go.datum.net/datumctl/internal/picker"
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

			Creating your first organization means agreeing to Datum's Terms
			of Service and Privacy Policy, as in the cloud portal. In a terminal
			datumctl shows them and asks. Elsewhere pass --accept-terms. Agents
			must show the person the terms and ask before passing it.

			New accounts get a quick security check first, as in the portal:
			the command waits for it, and stops if the account is under review
			or suspended. It then waits until you have access to the new
			organization and says what's left before it's ready to use.`),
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
		"Agree to Datum's Terms of Service and Privacy Policy. Agents: only after showing the person "+orgsetup.TermsOfServiceURL+" and "+orgsetup.PrivacyPolicyURL+" and asking")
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
	RecordUserTermsAcceptance(ctx context.Context) ([]orgsetup.Acceptance, error)
	RecordOrganizationTermsAcceptance(ctx context.Context, organization string) ([]orgsetup.Acceptance, error)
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
	// The portal asks for the terms only before someone's first
	// organization, so datumctl does the same.
	firstOrg := len(memberships) == 0
	agreed := o.acceptTerms
	if firstOrg && !agreed {
		if !interactive || o.output != "" {
			return customerrors.NewUserErrorWithHint(
				"Creating your first organization means agreeing to Datum's terms.",
				orgsetup.TermsText+"\nRun this again with --accept-terms once you agree. Agents: show the person this text and ask first.",
			)
		}
		if !confirmTerms(streams.In, streams.ErrOut) {
			return customerrors.NewUserError("No organization created: you need to agree to the terms first.")
		}
		agreed = true
	}

	if agreed && !o.dryRun {
		// Record the person's own agreement first: once they're a member
		// of an organization, datumctl never asks again.
		if _, err := api.RecordUserTermsAcceptance(ctx); err != nil {
			return customerrors.WrapUserErrorWithHint(
				"No organization created: we couldn't record that you agreed to the terms.",
				"Try again in a moment.", err)
		}
	}

	org, err := api.CreateOrganization(ctx, displayName, contact, o.dryRun)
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
	if rolesErr != nil && !errors.Is(rolesErr, orgsetup.ErrRolesTimeout) {
		return rolesErr
	}

	if agreed {
		// Agreeing on the organization's behalf needs its owner role.
		retry := fmt.Sprintf("Run 'datumctl terms accept --organization %s --accept-terms' to record it", orgID)
		if rolesErr != nil {
			fmt.Fprintf(streams.ErrOut, "Warning: we haven't recorded that you agreed to the terms on the organization's behalf, because your access isn't ready yet. %s once it is.\n", retry)
		} else if _, err := api.RecordOrganizationTermsAcceptance(ctx, orgID); err != nil {
			fmt.Fprintf(streams.ErrOut, "Warning: we couldn't record that you agreed to the terms on the organization's behalf: %v\n%s.\n", err, retry)
		}
	}

	if o.output != "" {
		return printOrganization(streams.Out, org, o.output)
	}

	fmt.Fprintf(streams.Out, "✓ Created organization %s (%s).\n", displayName, orgID)
	if rolesErr != nil {
		fmt.Fprintf(streams.Out, "Your access is still being set up. Check in a minute with 'datumctl get organizations %s'.\n", orgID)
		return nil
	}
	result, err := check(ctx, orgID, displayName)
	if err != nil {
		fmt.Fprintf(streams.Out, "Check whether it's ready with 'datumctl get organizations %s'.\n", orgID)
		return nil
	}
	fmt.Fprintln(streams.Out, nextStep(result))
	return nil
}

// confirmTerms shows the portal's agreement and reads a y/N answer.
func confirmTerms(in io.Reader, out io.Writer) bool {
	fmt.Fprintf(out, "\n%s\n\nAgree and continue? [y/N] ", orgsetup.TermsText)
	line, _ := bufio.NewReader(in).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}

// nextStep says what's left before the organization can be used.
func nextStep(r onboarding.Result) string {
	switch {
	case r.State == onboarding.Complete:
		return fmt.Sprintf("It's ready. Switch to it with 'datumctl ctx use %s'.", r.OrgID)
	case r.Reason == resourcemanagerv1alpha1.OrganizationOnboardingCompleteReasonBillingAccountMissing:
		return fmt.Sprintf("Its billing account isn't ready yet. Check again with 'datumctl get organizations %s', or finish setup in the portal: %s", r.OrgID, r.ActionURL)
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
