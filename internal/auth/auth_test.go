package auth

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// fakeKeyringBackend is an in-memory keyringBackend used so tests never
// touch a real OS keychain. It mirrors the "not found" contract the real
// backend must honor: Get on a missing key returns ErrNotFound.
type fakeKeyringBackend struct {
	data map[string]string // keyed by "service/user"
}

func newFakeKeyringBackend() *fakeKeyringBackend {
	return &fakeKeyringBackend{data: make(map[string]string)}
}

func (f *fakeKeyringBackend) key(service, user string) string { return service + "/" + user }

func (f *fakeKeyringBackend) Set(service, user, pass string) error {
	f.data[f.key(service, user)] = pass
	return nil
}

func (f *fakeKeyringBackend) Get(service, user string) (string, error) {
	v, ok := f.data[f.key(service, user)]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (f *fakeKeyringBackend) Delete(service, user string) error {
	k := f.key(service, user)
	if _, ok := f.data[k]; !ok {
		return ErrNotFound
	}
	delete(f.data, k)
	return nil
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return NewStoreWithBackend(newFakeKeyringBackend(), filepath.Join(t.TempDir(), "providers.json"))
}

func TestStoreSaveLoadRoundTrip(t *testing.T) {
	store := newTestStore(t)
	cred := Credential{
		Provider:  "acme",
		Method:    MethodAPIKey,
		APIKey:    "sk-test-123",
		ExpiresAt: time.Time{},
	}
	if err := store.Save("acme", cred); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := store.Load("acme")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Provider != cred.Provider || got.Method != cred.Method || got.APIKey != cred.APIKey {
		t.Fatalf("Load returned %+v, want %+v", got, cred)
	}
}

func TestStoreLoadMissingReturnsErrNotFound(t *testing.T) {
	store := newTestStore(t)
	_, err := store.Load("nope")
	if err != ErrNotFound {
		t.Fatalf("Load on missing provider = %v, want ErrNotFound", err)
	}
}

func TestStoreDeleteRoundTrip(t *testing.T) {
	store := newTestStore(t)
	if err := store.Save("acme", Credential{Provider: "acme", Method: MethodAPIKey, APIKey: "k"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := store.Delete("acme"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Load("acme"); err != ErrNotFound {
		t.Fatalf("Load after Delete = %v, want ErrNotFound", err)
	}
}

func TestCachedKeyringGetHitsBackendOnce(t *testing.T) {
	inner := newFakeKeyringBackend()
	counter := &countingKeyring{inner: inner}
	store := NewStoreWithBackend(newCachedKeyring(counter), filepath.Join(t.TempDir(), "providers.json"))

	if _, err := store.Load("missing"); err != ErrNotFound {
		t.Fatalf("first miss = %v, want ErrNotFound", err)
	}
	if _, err := store.Load("missing"); err != ErrNotFound {
		t.Fatalf("cached miss = %v, want ErrNotFound", err)
	}
	if counter.gets != 1 {
		t.Fatalf("miss Get count = %d, want 1", counter.gets)
	}

	if err := store.Save("acme", Credential{Provider: "acme", Method: MethodAPIKey, APIKey: "k"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := store.Load("acme"); err != nil {
		t.Fatalf("Load after Save: %v", err)
	}
	if _, err := store.Load("acme"); err != nil {
		t.Fatalf("second Load after Save: %v", err)
	}
	if counter.gets != 1 {
		t.Fatalf("Get count after write-through Save = %d, want 1 (still only the miss)", counter.gets)
	}

	if err := store.Delete("acme"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Load("acme"); err != ErrNotFound {
		t.Fatalf("Load after Delete = %v, want ErrNotFound", err)
	}
	if counter.gets != 2 {
		t.Fatalf("Get count after Delete = %d, want 2", counter.gets)
	}
}

type countingKeyring struct {
	inner keyringBackend
	gets  int
}

func (c *countingKeyring) Set(service, user, pass string) error {
	return c.inner.Set(service, user, pass)
}

func (c *countingKeyring) Get(service, user string) (string, error) {
	c.gets++
	return c.inner.Get(service, user)
}

func (c *countingKeyring) Delete(service, user string) error {
	return c.inner.Delete(service, user)
}

func TestStoreDeleteNeverSavedIsNoop(t *testing.T) {
	store := newTestStore(t)
	if err := store.Delete("never-saved"); err != nil {
		t.Fatalf("Delete on never-saved provider should be a no-op success, got %v", err)
	}
}

func TestStoreList(t *testing.T) {
	store := newTestStore(t)

	names, err := store.List()
	if err != nil {
		t.Fatalf("List on empty store: %v", err)
	}
	if len(names) != 0 {
		t.Fatalf("List on empty store = %v, want empty", names)
	}

	if err := store.Save("beta", Credential{Provider: "beta", Method: MethodAPIKey, APIKey: "k"}); err != nil {
		t.Fatalf("Save beta: %v", err)
	}
	if err := store.Save("alpha", Credential{Provider: "alpha", Method: MethodAPIKey, APIKey: "k"}); err != nil {
		t.Fatalf("Save alpha: %v", err)
	}
	// Saving the same provider twice should not duplicate the index entry.
	if err := store.Save("alpha", Credential{Provider: "alpha", Method: MethodAPIKey, APIKey: "k2"}); err != nil {
		t.Fatalf("Save alpha again: %v", err)
	}

	names, err = store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(names) != 2 {
		t.Fatalf("List = %v, want 2 entries", names)
	}

	if err := store.Delete("beta"); err != nil {
		t.Fatalf("Delete beta: %v", err)
	}
	names, err = store.List()
	if err != nil {
		t.Fatalf("List after delete: %v", err)
	}
	if len(names) != 1 || names[0] != "alpha" {
		t.Fatalf("List after delete = %v, want [alpha]", names)
	}
}

func TestLoginAPIKey(t *testing.T) {
	store := newTestStore(t)
	if err := LoginAPIKey(store, "acme", "sk-abc"); err != nil {
		t.Fatalf("LoginAPIKey: %v", err)
	}
	cred, err := store.Load("acme")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cred.Method != MethodAPIKey || cred.APIKey != "sk-abc" || !cred.ExpiresAt.IsZero() {
		t.Fatalf("Load = %+v, want api key credential that never expires", cred)
	}
}

func TestAuthBoundariesUseCanonicalProvider(t *testing.T) {
	clearAuthEnv(t)
	withFakeHome(t)
	store := newTestStore(t)
	if err := LoginAPIKey(store, " Claude ", "sk-alias"); err != nil {
		t.Fatal(err)
	}
	status, err := GetStatus(store, "ANTHROPIC")
	if err != nil || !status.Authenticated || status.Provider != "anthropic" {
		t.Fatalf("GetStatus() = %+v, %v", status, err)
	}
	if got := Resolve(context.Background(), store, "claude"); got.Provider != "anthropic" || got.Token != "sk-alias" {
		t.Fatalf("Resolve() = %+v", got)
	}
	if err := Logout(store, "CLAUDE"); err != nil {
		t.Fatal(err)
	}
	status, err = GetStatus(store, "anthropic")
	if err != nil || status.Authenticated {
		t.Fatalf("status after logout = %+v, %v", status, err)
	}
}

func TestCanonicalProviderReadsAndDeletesLegacyAliasCredential(t *testing.T) {
	backend := newFakeKeyringBackend()
	store := NewStoreWithBackend(backend, filepath.Join(t.TempDir(), "providers.json"))
	if err := backend.Set(keyringService, "claude", `{"provider":"claude","method":"api_key","api_key":"legacy"}`); err != nil {
		t.Fatal(err)
	}
	if err := store.writeIndex([]string{"claude"}); err != nil {
		t.Fatal(err)
	}
	credential, err := store.Load("anthropic")
	if err != nil || credential.APIKey != "legacy" {
		t.Fatalf("Load() = %+v, %v", credential, err)
	}
	names, err := store.List()
	if err != nil || len(names) != 1 || names[0] != "anthropic" {
		t.Fatalf("List() = %v, %v", names, err)
	}
	if err := store.Delete("anthropic"); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Get(keyringService, "claude"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("legacy alias remains after delete: %v", err)
	}
}

func TestGetStatusNotAuthenticated(t *testing.T) {
	store := newTestStore(t)
	st, err := GetStatus(store, "acme")
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if st.Authenticated {
		t.Fatalf("GetStatus.Authenticated = true, want false for never-logged-in provider")
	}
	if st.Provider != "acme" {
		t.Fatalf("GetStatus.Provider = %q, want acme", st.Provider)
	}
}

func TestGetStatusAPIKeyNeverExpires(t *testing.T) {
	store := newTestStore(t)
	if err := LoginAPIKey(store, "acme", "sk-abc"); err != nil {
		t.Fatalf("LoginAPIKey: %v", err)
	}
	st, err := GetStatus(store, "acme")
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if !st.Authenticated || st.ExpiresIn != "never" {
		t.Fatalf("GetStatus = %+v, want authenticated with ExpiresIn=never", st)
	}
}

func TestGetStatusExpired(t *testing.T) {
	store := newTestStore(t)
	if err := store.Save("acme", Credential{
		Provider:  "acme",
		Method:    MethodOAuthPKCE,
		ExpiresAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	st, err := GetStatus(store, "acme")
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if st.ExpiresIn != "expired" {
		t.Fatalf("ExpiresIn = %q, want expired", st.ExpiresIn)
	}
}

func TestListStatus(t *testing.T) {
	store := newTestStore(t)
	if err := LoginAPIKey(store, "alpha", "k1"); err != nil {
		t.Fatalf("LoginAPIKey alpha: %v", err)
	}
	if err := LoginAPIKey(store, "beta", "k2"); err != nil {
		t.Fatalf("LoginAPIKey beta: %v", err)
	}

	statuses, err := ListStatus(store)
	if err != nil {
		t.Fatalf("ListStatus: %v", err)
	}
	if len(statuses) != 2 {
		t.Fatalf("ListStatus = %v, want 2 entries", statuses)
	}
	for _, st := range statuses {
		if !st.Authenticated {
			t.Fatalf("ListStatus entry %+v not authenticated", st)
		}
	}
}

func TestLogout(t *testing.T) {
	store := newTestStore(t)
	if err := LoginAPIKey(store, "acme", "sk-abc"); err != nil {
		t.Fatalf("LoginAPIKey: %v", err)
	}
	if err := Logout(store, "acme"); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	st, err := GetStatus(store, "acme")
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if st.Authenticated {
		t.Fatalf("GetStatus after Logout = %+v, want not authenticated", st)
	}
}

func TestLoginAzureStoresSettingsWithKey(t *testing.T) {
	t.Setenv("AZURE_OPENAI_API_KEY", "")
	store := newTestStore(t)
	settings := AzureSettings{Endpoint: "https://res.openai.azure.com", Deployment: "gpt-4o", APIVersion: "2024-10-21"}
	if err := LoginAzure(store, "az-key", settings); err != nil {
		t.Fatalf("LoginAzure: %v", err)
	}
	if got := StoredAzureSettings(store); got != settings {
		t.Fatalf("StoredAzureSettings = %+v, want %+v", got, settings)
	}
	if rc := resolveGeneric(store, "azure"); rc.Token != "az-key" {
		t.Fatalf("resolved azure token = %q, want az-key", rc.Token)
	}
	if err := LoginAPIKey(store, "azure", "other-key"); err != nil {
		t.Fatalf("LoginAPIKey: %v", err)
	}
	if got := StoredAzureSettings(store); got != (AzureSettings{}) {
		t.Fatalf("key-only login kept settings %+v", got)
	}
}

func TestRememberAzureDeploymentPreservesLogin(t *testing.T) {
	store := newTestStore(t)
	if err := RememberAzureDeployment(store, "only-env"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("azure"); !errors.Is(err, ErrNotFound) {
		t.Fatal("unexpected persisted credential")
	}
	settings := AzureSettings{Endpoint: "https://instance.openai.azure.com", APIVersion: "preview"}
	if err := LoginAzure(store, "test-key", settings); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"team-first", "team-second"} {
		if err := RememberAzureDeployment(store, name); err != nil {
			t.Fatal(err)
		}
		cred, err := store.Load("azure")
		settings.Deployment = name
		if err != nil || cred.AzureSettings != settings || cred.APIKey != "test-key" {
			t.Fatal("updated deployment did not retain login settings")
		}
	}
}
