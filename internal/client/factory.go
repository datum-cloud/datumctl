package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"go.datum.net/datumctl/internal/authutil"
	"go.datum.net/datumctl/internal/datumconfig"
	customerrors "go.datum.net/datumctl/internal/errors"
	"go.datum.net/datumctl/internal/miloapi"
	"go.datum.net/datumctl/internal/onboarding"
	"go.datum.net/datumctl/internal/version"
	"golang.org/x/oauth2"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/discovery"
	diskcached "k8s.io/client-go/discovery/cached/disk"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/homedir"
	"k8s.io/kubectl/pkg/cmd/util"
)

// errorClientConfig implements clientcmd.ClientConfig for cases where building
// the REST config fails (e.g. user not logged in). Returning this instead of
// panicking allows shell completion to degrade gracefully.
type errorClientConfig struct{ err error }

func (e *errorClientConfig) RawConfig() (clientcmdapi.Config, error) {
	return clientcmdapi.Config{}, e.err
}
func (e *errorClientConfig) ClientConfig() (*rest.Config, error)  { return nil, e.err }
func (e *errorClientConfig) Namespace() (string, bool, error)     { return "default", false, nil }
func (e *errorClientConfig) ConfigAccess() clientcmd.ConfigAccess { return nil }

type DatumCloudFactory struct {
	util.Factory
	ConfigFlags *CustomConfigFlags
}

type CustomConfigFlags struct {
	*genericclioptions.ConfigFlags
	Project             *string
	Organization        *string
	PlatformWide        *bool
	Context             context.Context
	SkipOnboardingCheck bool
	// ForceUserControlPlane routes the request to the user control plane and
	// skips org onboarding checks. Used for user-scoped discovery commands
	// such as listing organization memberships.
	ForceUserControlPlane bool
}

func (factory *DatumCloudFactory) AddFlags(flags *pflag.FlagSet) {
	factory.ConfigFlags.AddFlags(flags)
	flags.StringVar(factory.ConfigFlags.Project, "project", "", "project name")
	flags.StringVar(factory.ConfigFlags.Organization, "organization", "", "organization name")
	flags.BoolVar(factory.ConfigFlags.PlatformWide, "platform-wide", false, "access the platform root instead of a project or organization control plane")
}

func (factory *DatumCloudFactory) AddFlagMutualExclusions(cmd interface{ MarkFlagsMutuallyExclusive(...string) }) {
	cmd.MarkFlagsMutuallyExclusive("project", "organization", "platform-wide")
}

func (c *CustomConfigFlags) ToRESTConfig() (*rest.Config, error) {
	config, err := c.ConfigFlags.ToRESTConfig()
	if err != nil {
		return nil, err
	}
	ctxEntry, session, err := c.loadDatumContext()
	if err != nil {
		return nil, err
	}
	if c.APIServer != nil && *c.APIServer != "" {
		config.Host = *c.APIServer
	}
	if c.Insecure != nil && *c.Insecure {
		config.Insecure = true
	}
	if c.TLSServerName != nil && *c.TLSServerName != "" {
		config.ServerName = *c.TLSServerName
	}

	userKey, err := sessionUserKey(session)
	if err != nil {
		return nil, err
	}
	tknSrc, err := authutil.GetTokenSourceForUser(c.Context, userKey)
	if err != nil {
		return nil, err
	}

	scope, err := c.resolveScope(ctxEntry)
	if err != nil {
		return nil, err
	}
	projectID, organizationID, platformWide := scope.Project, scope.Organization, scope.PlatformWide

	if c.ForceUserControlPlane {
		projectID = ""
		organizationID = ""
		platformWide = false
	}

	// Onboarding is enforced only for org- or project-scoped API calls.
	// User control plane and platform-wide requests are left open so discovery
	// commands (for example listing organization memberships) still work when
	// the active context points at an incomplete organization.
	if !c.SkipOnboardingCheck && !platformWide && !c.ForceUserControlPlane {
		if err := c.ensureOnboardingComplete(userKey, tknSrc, projectID, organizationID, ctxEntry); err != nil {
			return nil, err
		}
	}

	config.WrapTransport = func(rt http.RoundTripper) http.RoundTripper {
		return &oauth2.Transport{Source: tknSrc, Base: rt}
	}

	baseServer, err := c.resolveBaseServer(userKey, session)
	if err != nil {
		return nil, err
	}

	switch {
	case platformWide:
		config.Host = baseServer
	case organizationID != "":
		config.Host = miloapi.OrgControlPlaneURL(baseServer, organizationID)
	case projectID != "":
		config.Host = miloapi.ProjectControlPlaneURL(baseServer, projectID)
	default:
		userID, err := authutil.GetUserIDFromTokenForUser(userKey)
		if err != nil {
			return nil, fmt.Errorf("failed to get user ID from token: %w", err)
		}
		config.Host = miloapi.UserControlPlaneURL(baseServer, userID)
	}

	if session != nil {
		ep := session.Endpoint
		if (c.TLSServerName == nil || *c.TLSServerName == "") && ep.TLSServerName != "" {
			config.ServerName = ep.TLSServerName
		}
		if (c.Insecure == nil || !*c.Insecure) && ep.InsecureSkipTLSVerify {
			config.Insecure = true
		}
		if len(config.CAData) == 0 && ep.CertificateAuthorityData != "" {
			epTLS, err := sessionEndpointTLS(session)
			if err != nil {
				return nil, err
			}
			config.CAData = epTLS.CAData
		}
	}

	return config, nil
}

func (c *CustomConfigFlags) ToRawKubeConfigLoader() clientcmd.ClientConfig {
	restConfig, err := c.ToRESTConfig()
	if err != nil {
		return &errorClientConfig{err: err}
	}
	kubeConfig := &clientcmdapi.Config{
		Clusters: map[string]*clientcmdapi.Cluster{
			"inmemory": {
				Server:                   restConfig.Host,
				CertificateAuthorityData: restConfig.CAData,
				InsecureSkipTLSVerify:    restConfig.Insecure,
			},
		},
		AuthInfos: map[string]*clientcmdapi.AuthInfo{
			"inmemory": {
				Token:                 restConfig.BearerToken,
				ClientCertificateData: restConfig.CertData,
				ClientKeyData:         restConfig.KeyData,
			},
		},
		Contexts: map[string]*clientcmdapi.Context{
			"inmemory": {
				Cluster:   "inmemory",
				AuthInfo:  "inmemory",
				Namespace: "",
			},
		},
		CurrentContext: "inmemory",
	}

	overrides := &clientcmd.ConfigOverrides{}

	if c.ConfigFlags.Namespace != nil && *c.ConfigFlags.Namespace != "" {
		overrides.Context.Namespace = *c.ConfigFlags.Namespace
	} else {
		ctxEntry, _, err := c.loadDatumContext()
		if err == nil && ctxEntry != nil && ctxEntry.Namespace != "" {
			overrides.Context.Namespace = ctxEntry.Namespace
		}
	}

	if c.APIServer != nil && *c.APIServer != "" {
		overrides.ClusterInfo.Server = *c.APIServer
	}

	if c.Insecure != nil && *c.Insecure {
		overrides.ClusterInfo.InsecureSkipTLSVerify = true
	}

	if c.Impersonate != nil && *c.Impersonate != "" {
		overrides.AuthInfo.Impersonate = *c.Impersonate
	}

	if c.ImpersonateGroup != nil && len(*c.ImpersonateGroup) > 0 {
		overrides.AuthInfo.ImpersonateGroups = *c.ImpersonateGroup
	}

	if c.ImpersonateUID != nil && *c.ImpersonateUID != "" {
		overrides.AuthInfo.ImpersonateUID = *c.ImpersonateUID
	}

	return clientcmd.NewDefaultClientConfig(*kubeConfig, overrides)
}

// ToDiscoveryClient overrides the embedded ConfigFlags method so that discovery
// requests are sent to the scope-correct control plane (project, org, etc.)
// rather than always using the user control plane. The embedded method calls
// f.ToRESTConfig() on *ConfigFlags, which bypasses our CustomConfigFlags
// override — this method fixes that by calling c.ToRESTConfig() directly.
func (c *CustomConfigFlags) ToDiscoveryClient() (discovery.CachedDiscoveryInterface, error) {
	config, err := c.ToRESTConfig()
	if err != nil {
		return nil, err
	}

	cacheDir := filepath.Join(homedir.HomeDir(), ".kube", "cache")
	httpCacheDir := filepath.Join(cacheDir, "http")
	discoveryCacheDir := filepath.Join(cacheDir, "discovery", config.Host)

	return diskcached.NewCachedDiscoveryClientForConfig(config, discoveryCacheDir, httpCacheDir, 6*time.Hour)
}

// ToRESTMapper overrides the embedded ConfigFlags method for the same reason as
// ToDiscoveryClient: the embedded toRESTMapper calls f.ToDiscoveryClient() on
// *ConfigFlags, which would bypass our ToDiscoveryClient override.
func (c *CustomConfigFlags) ToRESTMapper() (meta.RESTMapper, error) {
	discoveryClient, err := c.ToDiscoveryClient()
	if err != nil {
		return nil, err
	}

	mapper := restmapper.NewDeferredDiscoveryRESTMapper(discoveryClient)
	expander := restmapper.NewShortcutExpander(mapper, discoveryClient, nil)
	return expander, nil
}

// loadDatumContext resolves the active v1beta1 session and current context,
// if any. Returns (nil, nil, nil) when no session exists, letting callers
// fall back to the user-key path which bootstraps from keyring if needed.
func (c *CustomConfigFlags) loadDatumContext() (*datumconfig.DiscoveredContext, *datumconfig.Session, error) {
	cfg, err := datumconfig.LoadAuto()
	if err != nil {
		return nil, nil, err
	}
	if err := authutil.EnsureUserKeysMigrated(cfg); err != nil {
		return nil, nil, err
	}
	// CurrentContextEntryE resolves a pending DATUM_SESSION override before
	// consulting it, so a stale value fails here with a clear error instead of
	// silently building a REST config for the real active session.
	ctxEntry, err := cfg.CurrentContextEntryE()
	if err != nil {
		return nil, nil, err
	}
	if ctxEntry == nil {
		// Under a session override with no context, still hand back the
		// overriding session so its endpoint and TLS settings apply.
		if datumconfig.HasSessionOverride() {
			session, err := cfg.ActiveSessionEntryE()
			if err != nil {
				return nil, nil, err
			}
			return nil, session, nil
		}
		return nil, nil, nil
	}
	session := cfg.SessionByName(ctxEntry.Session)
	return ctxEntry, session, nil
}

// resolveBaseServer picks the base API server: the --server flag when set,
// else the shared session-endpoint resolution (session endpoint, falling back
// to the keyring API hostname).
func (c *CustomConfigFlags) resolveBaseServer(userKey string, session *datumconfig.Session) (string, error) {
	if c.APIServer != nil && *c.APIServer != "" {
		return datumconfig.CleanBaseServer(datumconfig.EnsureScheme(*c.APIServer)), nil
	}
	return sessionBaseServer(userKey, session)
}

// ResolvedScope returns the effective project, organization, and platform-wide
// flag for this request by running the same flags → env → active-context
// resolution that ToRESTConfig uses internally. Callers that need to know
// whether any scope is available before making API calls should use this
// instead of inspecting ConfigFlags fields directly.
func (c *CustomConfigFlags) ResolvedScope() (project, org string, platformWide bool, err error) {
	scope, err := c.ResolvedScopeDetails()
	if err != nil {
		return "", "", false, err
	}
	return scope.Project, scope.Organization, scope.PlatformWide, nil
}

// ScopeSource says what chose a request's scope.
type ScopeSource string

const (
	// ScopeSourceNone means nothing chose a scope: the request targets the
	// user control plane.
	ScopeSourceNone ScopeSource = ""
	// ScopeSourceFlag means --project, --organization, or --platform-wide.
	ScopeSourceFlag ScopeSource = "flag"
	// ScopeSourceEnv means DATUM_PROJECT or DATUM_ORGANIZATION.
	ScopeSourceEnv ScopeSource = "env"
	// ScopeSourceContext means the active context filled in the scope because
	// no flag or environment variable did.
	ScopeSourceContext ScopeSource = "context"
)

// Scope is the control plane a request targets and where that choice came
// from. At most one of Project, Organization, or PlatformWide is set; none is
// when Source is ScopeSourceNone.
type Scope struct {
	Project      string
	Organization string
	PlatformWide bool
	Source       ScopeSource
	// ProjectOrganization is the organization Project belongs to. It is only
	// known when the active context chose the project; a --project flag or
	// DATUM_PROJECT carries no organization.
	ProjectOrganization string
}

// ResolvedScopeDetails is ResolvedScope plus where the scope came from, for
// commands that want to tell the user which control plane they are about to
// act on and why.
func (c *CustomConfigFlags) ResolvedScopeDetails() (Scope, error) {
	ctxEntry, _, err := c.loadDatumContext()
	if err != nil {
		return Scope{}, err
	}
	return c.resolveScope(ctxEntry)
}

// resolveScope picks the org/project/platform-wide scope for the request. It
// tries, in order: flags → environment variables → active context. Returns an
// error if the inputs are contradictory.
func (c *CustomConfigFlags) resolveScope(ctxEntry *datumconfig.DiscoveredContext) (Scope, error) {
	platformWide := c.PlatformWide != nil && *c.PlatformWide
	projectID := ""
	organizationID := ""
	source := ScopeSourceNone

	if c.Project != nil && *c.Project != "" {
		projectID = *c.Project
	}
	if c.Organization != nil && *c.Organization != "" {
		organizationID = *c.Organization
	}

	if platformWide && (projectID != "" || organizationID != "") {
		return Scope{}, fmt.Errorf("--platform-wide cannot be used with --project or --organization")
	}
	if platformWide || projectID != "" || organizationID != "" {
		source = ScopeSourceFlag
	}

	if source == ScopeSourceNone {
		if envProject := os.Getenv("DATUM_PROJECT"); envProject != "" {
			projectID = envProject
		}
		if envOrg := os.Getenv("DATUM_ORGANIZATION"); envOrg != "" {
			organizationID = envOrg
		}
		if projectID != "" && organizationID != "" {
			return Scope{}, fmt.Errorf("DATUM_PROJECT and DATUM_ORGANIZATION cannot both be set")
		}
		if projectID != "" || organizationID != "" {
			source = ScopeSourceEnv
		}
	}

	// Active context fills in when flags/env don't. Project scope wins over
	// org scope when the context is project-scoped.
	projectOrg := ""
	if source == ScopeSourceNone && ctxEntry != nil {
		if ctxEntry.ProjectID != "" {
			projectID = ctxEntry.ProjectID
			projectOrg = ctxEntry.OrganizationID
		} else {
			organizationID = ctxEntry.OrganizationID
		}
		if projectID != "" || organizationID != "" {
			source = ScopeSourceContext
		}
	}

	if projectID != "" && organizationID != "" {
		return Scope{}, fmt.Errorf("exactly one of --project or --organization must be provided")
	}

	if source == ScopeSourceFlag || source == ScopeSourceEnv {
		if err := validateProjectName(projectID, source); err != nil {
			return Scope{}, err
		}
	}

	return Scope{
		Project:             projectID,
		Organization:        organizationID,
		PlatformWide:        platformWide,
		Source:              source,
		ProjectOrganization: projectOrg,
	}, nil
}

func (c *CustomConfigFlags) ensureOnboardingComplete(
	userKey string,
	tknSrc oauth2.TokenSource,
	projectID, organizationID string,
	ctxEntry *datumconfig.DiscoveredContext,
) error {
	orgID := onboarding.ResolveOrgID(projectID, organizationID, ctxEntry)
	if orgID == "" {
		return nil
	}

	userID, err := authutil.GetUserIDFromTokenForUser(userKey)
	if err != nil {
		return fmt.Errorf("failed to get user ID from token: %w", err)
	}

	apiHostname, err := authutil.GetAPIHostnameForUser(userKey)
	if err != nil {
		return err
	}

	result, err := onboarding.CheckOrg(c.Context, apiHostname, tknSrc, userID, orgID, "")
	if err != nil {
		// Surface auth failures as such instead of a misleading "not ready yet".
		if userErr, ok := customerrors.IsUserError(err); ok {
			return userErr
		}
		var statusErr *onboarding.HTTPStatusError
		if errors.As(err, &statusErr) && statusErr.IsAuthFailure() {
			return customerrors.WrapUserErrorWithHint(
				"Your session is no longer valid.",
				"Run 'datumctl login' to re-authenticate.",
				err,
			)
		}
		var retrieveErr *oauth2.RetrieveError
		if errors.As(err, &retrieveErr) {
			return customerrors.WrapUserErrorWithHint(
				"We couldn't refresh your session.",
				"Run 'datumctl login' to re-authenticate.",
				err,
			)
		}
		return customerrors.WrapUserErrorWithHint(
			"We couldn't check whether this organization is ready yet.",
			"If you just finished setup in the portal, wait a moment and try again.",
			err,
		)
	}
	return onboarding.UserError(result)
}

func NewDatumFactory(ctx context.Context) (*DatumCloudFactory, error) {
	baseConfigFlags := genericclioptions.NewConfigFlags(true)
	baseConfigFlags = baseConfigFlags.WithWrapConfigFn(func(*rest.Config) *rest.Config {
		config, err := NewRestConfig(ctx)
		if err != nil {
			// Return a broken config so the error surfaces at request time
			// (e.g. "please run datumctl login") rather than crashing
			// the process — which is especially important during shell completion.
			return &rest.Config{Host: "http://localhost:0", UserAgent: version.UserAgent()}
		}
		return config
	})
	baseConfigFlags.KubeConfig = nil
	baseConfigFlags.CacheDir = nil
	baseConfigFlags.KeyFile = nil
	baseConfigFlags.CertFile = nil
	baseConfigFlags.ClusterName = nil
	baseConfigFlags.Context = nil
	configFlags := &CustomConfigFlags{
		ConfigFlags: baseConfigFlags,
		Context:     ctx,
		Project: func() *string {
			m := ""
			return &m
		}(),
		Organization: func() *string {
			m := ""
			return &m
		}(),
		PlatformWide: func() *bool {
			b := false
			return &b
		}(),
	}
	f := util.NewFactory(configFlags)
	return &DatumCloudFactory{
		Factory:     f,
		ConfigFlags: configFlags,
	}, nil
}

// validateProjectName rejects a project given in the "org/project" form that
// 'datumctl ctx list' prints. Project names never contain "/".
func validateProjectName(project string, source ScopeSource) error {
	if !strings.Contains(project, "/") {
		return nil
	}
	name := "<project>"
	if parts := strings.Split(project, "/"); len(parts) == 2 && parts[1] != "" {
		name = parts[1]
	}
	setting, use := "--project", "--project "+name
	if source == ScopeSourceEnv {
		setting, use = "DATUM_PROJECT", "DATUM_PROJECT="+name
	}
	return customerrors.NewUserErrorWithHint(
		fmt.Sprintf("%s takes a project name, not org/project: %q", setting, project),
		fmt.Sprintf("Use %s", use),
	)
}
