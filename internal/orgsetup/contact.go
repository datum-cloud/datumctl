package orgsetup

import (
	"fmt"
	"net/mail"
	"os"
	"regexp"
	"strings"

	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"
	"sigs.k8s.io/yaml"
)

// Contact is an organization's contact details: who to contact about the
// organization and its postal address. Billing copies them onto the
// organization's billing account.
type Contact struct {
	Name         string  `json:"name,omitempty"`
	Email        string  `json:"email,omitempty"`
	BusinessName string  `json:"businessName,omitempty"`
	Address      Address `json:"address,omitempty"`
}

// Address is a postal address.
type Address struct {
	Line1      string `json:"line1,omitempty"`
	Line2      string `json:"line2,omitempty"`
	City       string `json:"city,omitempty"`
	Region     string `json:"region,omitempty"`
	PostalCode string `json:"postalCode,omitempty"`
	// Country is an ISO 3166-1 alpha-2 code, such as US.
	Country string `json:"country,omitempty"`
}

// LoadContactFile reads contact details from a JSON or YAML file.
func LoadContactFile(path string) (Contact, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Contact{}, err
	}
	var c Contact
	if err := yaml.UnmarshalStrict(data, &c); err != nil {
		return Contact{}, fmt.Errorf("read contact details from %s: %w", path, err)
	}
	return c, nil
}

// Merge returns c with every non-empty field of override applied on top.
func (c Contact) Merge(override Contact) Contact {
	pick := func(base, over string) string {
		if strings.TrimSpace(over) != "" {
			return over
		}
		return base
	}
	return Contact{
		Name:         pick(c.Name, override.Name),
		Email:        pick(c.Email, override.Email),
		BusinessName: pick(c.BusinessName, override.BusinessName),
		Address: Address{
			Line1:      pick(c.Address.Line1, override.Address.Line1),
			Line2:      pick(c.Address.Line2, override.Address.Line2),
			City:       pick(c.Address.City, override.Address.City),
			Region:     pick(c.Address.Region, override.Address.Region),
			PostalCode: pick(c.Address.PostalCode, override.Address.PostalCode),
			Country:    pick(c.Address.Country, override.Address.Country),
		},
	}
}

// Normalize trims every field and upper-cases the country code.
func (c Contact) Normalize() Contact {
	t := strings.TrimSpace
	return Contact{
		Name:         t(c.Name),
		Email:        t(c.Email),
		BusinessName: t(c.BusinessName),
		Address: Address{
			Line1:      t(c.Address.Line1),
			Line2:      t(c.Address.Line2),
			City:       t(c.Address.City),
			Region:     t(c.Address.Region),
			PostalCode: t(c.Address.PostalCode),
			Country:    strings.ToUpper(t(c.Address.Country)),
		},
	}
}

// countriesWithRegion are the countries whose postal addresses need a state,
// province or prefecture.
var countriesWithRegion = map[string]bool{
	"AU": true, "BR": true, "CA": true, "CN": true, "IN": true,
	"JP": true, "MX": true, "US": true,
}

var countryCode = regexp.MustCompile(`^[A-Z]{2}$`)

// Problems lists what's missing or invalid, as flag names a person can fix.
// Unlike the portal, which only needs a country, it asks for a full postal
// address, so organizations set up from the terminal never reach invoicing
// with only a country.
func (c Contact) Problems() []string {
	var problems []string
	missing := func(value, flag string) {
		if value == "" {
			problems = append(problems, fmt.Sprintf("--%s is required", flag))
		}
	}
	missing(c.Name, "contact-name")
	missing(c.Email, "contact-email")
	if c.Email != "" {
		if addr, err := mail.ParseAddress(c.Email); err != nil || addr.Address != c.Email {
			problems = append(problems, fmt.Sprintf("--contact-email %q isn't an email address", c.Email))
		}
	}
	missing(c.Address.Line1, "address-line1")
	missing(c.Address.City, "city")
	missing(c.Address.PostalCode, "postal-code")
	missing(c.Address.Country, "country")
	if c.Address.Country != "" && !countryCode.MatchString(c.Address.Country) {
		problems = append(problems, fmt.Sprintf("--country %q must be a two-letter country code, such as US or GB", c.Address.Country))
	}
	if countriesWithRegion[c.Address.Country] && c.Address.Region == "" {
		problems = append(problems, fmt.Sprintf("--region is required for addresses in %s", c.Address.Country))
	}
	if len(c.Name) > 256 {
		problems = append(problems, "--contact-name must be at most 256 characters")
	}
	if len(c.BusinessName) > 256 {
		problems = append(problems, "--business-name must be at most 256 characters")
	}
	return problems
}

// DisplayName is the name the portal would give an organization with these
// contact details: the business name, or else the contact's name.
func (c Contact) DisplayName() string {
	if c.BusinessName != "" {
		return c.BusinessName
	}
	return c.Name
}

// OrganizationContactInfo converts c to the Organization API's contact info.
func (c Contact) OrganizationContactInfo() *resourcemanagerv1alpha1.OrganizationContactInfo {
	return &resourcemanagerv1alpha1.OrganizationContactInfo{
		Email:        c.Email,
		Name:         c.Name,
		BusinessName: c.BusinessName,
		Address: &resourcemanagerv1alpha1.OrganizationAddress{
			Line1:      c.Address.Line1,
			Line2:      c.Address.Line2,
			City:       c.Address.City,
			Region:     c.Address.Region,
			PostalCode: c.Address.PostalCode,
			Country:    c.Address.Country,
		},
	}
}
