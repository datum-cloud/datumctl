package orgsetup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fullContact() Contact {
	return Contact{
		Name:  "Alex Smith",
		Email: "alex@acme.example",
		Address: Address{
			Line1: "1 Main St", City: "Austin", Region: "TX", PostalCode: "78701", Country: "US",
		},
	}
}

func TestProblems(t *testing.T) {
	tests := []struct {
		name   string
		edit   func(*Contact)
		expect []string
	}{
		{name: "complete", edit: func(*Contact) {}},
		{name: "region optional outside listed countries", edit: func(c *Contact) {
			c.Address.Country, c.Address.Region = "GB", ""
		}},
		{name: "missing everything", edit: func(c *Contact) { *c = Contact{} }, expect: []string{
			"--contact-name", "--contact-email", "--address-line1", "--city", "--postal-code", "--country",
		}},
		{name: "region needed in US", edit: func(c *Contact) { c.Address.Region = "" }, expect: []string{"--region is required for addresses in US"}},
		{name: "bad email", edit: func(c *Contact) { c.Email = "alex" }, expect: []string{"isn't an email address"}},
		{name: "email with display name", edit: func(c *Contact) { c.Email = "Alex <alex@acme.example>" }, expect: []string{"isn't an email address"}},
		{name: "bad country", edit: func(c *Contact) { c.Address.Country = "USA" }, expect: []string{"two-letter country code"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fullContact()
			tt.edit(&c)
			got := strings.Join(c.Problems(), "\n")
			if len(tt.expect) == 0 && got != "" {
				t.Fatalf("expected no problems, got:\n%s", got)
			}
			for _, want := range tt.expect {
				if !strings.Contains(got, want) {
					t.Errorf("expected %q in:\n%s", want, got)
				}
			}
		})
	}
}

func TestMergeAndNormalize(t *testing.T) {
	base := fullContact()
	got := base.Merge(Contact{Name: " Sam ", Address: Address{Country: "gb", Region: " "}}).Normalize()
	if got.Name != "Sam" || got.Email != base.Email || got.Address.Country != "GB" || got.Address.Region != "TX" {
		t.Fatalf("unexpected merge: %+v", got)
	}
}

func TestDisplayName(t *testing.T) {
	c := fullContact()
	if c.DisplayName() != "Alex Smith" {
		t.Fatalf("got %q", c.DisplayName())
	}
	c.BusinessName = "Acme Labs"
	if c.DisplayName() != "Acme Labs" {
		t.Fatalf("got %q", c.DisplayName())
	}
}

func TestLoadContactFile(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "contact.yaml")
	if err := os.WriteFile(yamlPath, []byte("name: Alex\nemail: alex@acme.example\naddress:\n  country: US\n  postalCode: \"78701\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadContactFile(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "Alex" || c.Address.PostalCode != "78701" {
		t.Fatalf("unexpected contact: %+v", c)
	}

	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"name":"Alex","phone":"123"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadContactFile(badPath); err == nil {
		t.Fatal("expected an unknown field to fail")
	}
}
