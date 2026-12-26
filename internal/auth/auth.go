package auth

import (
	"errors"
	"time"
)

// Method identifies how a provider's credential was obtained.
type Method string

const (
	MethodAPIKey     Method = "api_key"
	MethodOAuthPKCE  Method = "oauth_pkce"
	MethodDeviceCode Method = "device_code"
)

// Credential is the persisted authentication state for a single provider.
type Credential struct {
	Provider     string    `json:"provider"`
	Method       Method    `json:"method"`
	APIKey       string    `json:"api_key,omitempty"`
	AccessToken  string    `json:"access_token,omitempty"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"` // zero value = never expires (e.g. API keys)

	// ClientID, AuthURL, TokenURL, and Scopes mirror the ProviderOAuthConfig
	// that produced an OAuth credential (Method == MethodOAuthPKCE or
	// MethodDeviceCode). Persisting them lets AutoRefreshStored reconstruct
	// a ProviderOAuthConfig from the stored credential alone, so a caller
	// doing an automatic pre-expiry refresh doesn't need the user to
	// re-supply --client-id/--auth-url/--token-url every time.
	ClientID string   `json:"client_id,omitempty"`
	AuthURL  string   `json:"auth_url,omitempty"`
	TokenURL string   `json:"token_url,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`

	// AzureSettings holds the Azure OpenAI resource settings saved with an
	// Azure API key, so /login alone can configure a working Azure provider.
	AzureSettings
}

// AzureSettings are the non-secret Azure OpenAI resource settings stored
// beside an Azure API key. Config YAML and AZURE_OPENAI_* environment
// variables take precedence over them, as AZURE_OPENAI_API_KEY does over the
// stored key.
type AzureSettings struct {
	Endpoint   string `json:"endpoint,omitempty"`
	Deployment string `json:"deployment,omitempty"`
	APIVersion string `json:"api_version,omitempty"`
}

// LoginAPIKey stores a bring-your-own API key credential for provider. API
// keys never expire (ExpiresAt is left at its zero value).
func LoginAPIKey(store *Store, provider, apiKey string) error {
	provider = CanonicalProvider(provider)
	return store.Save(provider, Credential{
		Provider: provider,
		Method:   MethodAPIKey,
		APIKey:   apiKey,
	})
}

// LoginAzure stores an Azure OpenAI API key together with the resource
// settings it is used with.
func LoginAzure(store *Store, apiKey string, settings AzureSettings) error {
	return store.Save("azure", Credential{
		Provider:      "azure",
		Method:        MethodAPIKey,
		APIKey:        apiKey,
		AzureSettings: settings,
	})
}

// StoredAzureSettings returns the Azure settings saved by LoginAzure, or the
// zero value when none are stored.
func StoredAzureSettings(store *Store) AzureSettings {
	cred, err := store.Load("azure")
	if err != nil || cred.Method != MethodAPIKey {
		return AzureSettings{}
	}
	return cred.AzureSettings
}

// RememberAzureDeployment completes an existing Azure login after a user
// picks a deployment with /model. Never persist environment credentials.
func RememberAzureDeployment(store *Store, deployment string) error {
	cred, err := store.Load("azure")
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if cred.Method != MethodAPIKey || cred.Endpoint == "" || deployment == "" || deployment == cred.Deployment {
		return nil
	}
	cred.Deployment = deployment
	return store.Save("azure", *cred)
}

// Logout removes the stored credential for provider. It is idempotent:
// logging out a provider that was never logged in succeeds.
func Logout(store *Store, provider string) error {
	return store.Delete(CanonicalProvider(provider))
}

// Status is a point-in-time snapshot of a provider's authentication state,
// suitable for display by an `auth status` command.
type Status struct {
	Provider      string
	Method        Method
	Authenticated bool
	ExpiresAt     time.Time
	// ExpiresIn is a human-readable rendering of ExpiresAt: "never" for a
	// zero ExpiresAt, "expired" if ExpiresAt is in the past, otherwise a
	// duration string such as "2h14m0s".
	ExpiresIn string
}

// GetStatus reports the authentication status for provider. A provider
// with no stored credential is not an error: it yields
// Status{Authenticated: false}.
func GetStatus(store *Store, provider string) (Status, error) {
	provider = CanonicalProvider(provider)
	cred, err := store.Load(provider)
	if err != nil {
		if err == ErrNotFound {
			return Status{Provider: provider, Authenticated: false}, nil
		}
		return Status{}, err
	}
	return Status{
		Provider:      provider,
		Method:        cred.Method,
		Authenticated: true,
		ExpiresAt:     cred.ExpiresAt,
		ExpiresIn:     expiresInString(cred.ExpiresAt),
	}, nil
}

// ListStatus reports the authentication status for every provider known to
// store's index.
func ListStatus(store *Store) ([]Status, error) {
	names, err := store.List()
	if err != nil {
		return nil, err
	}
	statuses := make([]Status, 0, len(names))
	for _, name := range names {
		st, err := GetStatus(store, name)
		if err != nil {
			return nil, err
		}
		statuses = append(statuses, st)
	}
	return statuses, nil
}

// expiresInString renders an expiry time as described on Status.ExpiresIn.
func expiresInString(expiresAt time.Time) string {
	if expiresAt.IsZero() {
		return "never"
	}
	d := time.Until(expiresAt)
	if d <= 0 {
		return "expired"
	}
	return d.String()
}
