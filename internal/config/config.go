// Package config manages CLI profiles and resolves runtime configuration
// from flags, environment variables, and the config file.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/exploreomni/omni-cli/internal/oauth"
	"github.com/gofrs/flock"
	"golang.org/x/oauth2"
)

// Profile represents a saved API configuration.
type Profile struct {
	APIEndpoint    string `json:"apiEndpoint"`
	AuthMethod     string `json:"authMethod"`
	APIKey         string `json:"apiKey,omitempty"`
	AccessToken    string `json:"accessToken,omitempty"`
	RefreshToken   string `json:"refreshToken,omitempty"`
	TokenExpiresAt string `json:"tokenExpiresAt,omitempty"`
}

// Config is the on-disk config file format (compatible with the TS CLI).
type Config struct {
	Version             int                `json:"version"`
	DefaultProfile      string             `json:"defaultProfile,omitempty"`
	DefaultOutputFormat string             `json:"defaultOutputFormat,omitempty"`
	Profiles            map[string]Profile `json:"profiles"`
}

// Output format values.
const (
	FormatAuto  = "auto"
	FormatJSON  = "json"
	FormatHuman = "human"
)

// ValidOutputFormat reports whether s is a recognized output format name.
func ValidOutputFormat(s string) bool {
	switch s {
	case FormatAuto, FormatJSON, FormatHuman:
		return true
	}
	return false
}

// ResolveOutputFormat picks the effective output format.
// Precedence: flag > OMNI_OUTPUT_FORMAT env > config file > auto(TTY).
// An "auto" result from any layer resolves to "human" when isTTY, else "json".
func ResolveOutputFormat(flagValue string, isTTY bool) string {
	return FormatFromChoice(ChosenOutputFormat(flagValue), isTTY)
}

// FormatFromChoice resolves an explicit choice (or none) to the effective
// format. Callers that already hold the choice use this to avoid a second
// read of the config file.
func FormatFromChoice(chosen string, isTTY bool) string {
	if chosen == "" || chosen == FormatAuto {
		if isTTY {
			return FormatHuman
		}
		return FormatJSON
	}
	return chosen
}

// ChosenOutputFormat reports the format a user actually asked for, by flag,
// env, or config file, before the TTY fallback. It returns "" when nobody
// chose and the format is therefore down to auto-detection — the difference
// between "this output must be JSON" and "this happens to be a pipe".
// The value is trimmed and lowercased, so -o JSON reads as json.
func ChosenOutputFormat(flagValue string) string {
	if flagValue != "" {
		return normalizeFormat(flagValue)
	}
	if v := os.Getenv("OMNI_OUTPUT_FORMAT"); v != "" {
		return normalizeFormat(v)
	}
	if cfg, _ := Load(); cfg != nil && cfg.DefaultOutputFormat != "" {
		return normalizeFormat(cfg.DefaultOutputFormat)
	}
	return ""
}

// CheckOutputFormat rejects an unrecognized format from whichever of the flag
// or OMNI_OUTPUT_FORMAT wins, by ChosenOutputFormat's precedence. The config
// file's defaultOutputFormat is left alone: rejecting it here would also block
// `config set-format`, the command that fixes it.
func CheckOutputFormat(flagValue string) error {
	if flagValue != "" {
		if !ValidOutputFormat(normalizeFormat(flagValue)) {
			return fmt.Errorf("invalid output format %q (json, human, auto)", flagValue)
		}
		return nil
	}
	if v := os.Getenv("OMNI_OUTPUT_FORMAT"); v != "" && !ValidOutputFormat(normalizeFormat(v)) {
		return fmt.Errorf("invalid OMNI_OUTPUT_FORMAT %q (json, human, auto)", v)
	}
	return nil
}

func normalizeFormat(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// ResolvedConfig is the final runtime config after merging flags, env, and file.
type ResolvedConfig struct {
	Token   string
	BaseURL string
}

// Resolve builds the runtime config with precedence: flags > env > config file.
func Resolve(profileName, tokenFlag, baseURLFlag string) (*ResolvedConfig, error) {
	rc := &ResolvedConfig{}

	// Start from config file. A missing file is normal (env/flags may carry
	// everything); any other failure is remembered and reported below if the
	// config turns out to be needed, instead of masquerading as "no token".
	cfg, loadErr := Load()
	if loadErr != nil && errors.Is(loadErr, os.ErrNotExist) {
		loadErr = nil
	}
	var profile *Profile
	if cfg != nil {
		name := profileName
		if name == "" {
			name = cfg.DefaultProfile
		}
		if name != "" {
			p, ok := cfg.Profiles[name]
			if !ok {
				names := make([]string, 0, len(cfg.Profiles))
				for n := range cfg.Profiles {
					names = append(names, n)
				}
				sort.Strings(names)
				which := "profile"
				if profileName == "" {
					which = "default profile"
				}
				return nil, fmt.Errorf("%s %q not found in %s (available: %s)", which, name, ConfigPath(), strings.Join(names, ", "))
			}
			profile = &p
			rc.BaseURL = p.APIEndpoint
			switch p.AuthMethod {
			case "oauth":
				rc.Token = p.AccessToken
			default: // "api-key"
				rc.Token = p.APIKey
			}
		}
	}

	// Env vars override config file
	if v := os.Getenv("OMNI_API_TOKEN"); v != "" {
		rc.Token = v
	}
	if v := os.Getenv("OMNI_BASE_URL"); v != "" {
		rc.BaseURL = v
	}

	// Flags override everything
	if tokenFlag != "" {
		rc.Token = tokenFlag
	}
	if baseURLFlag != "" {
		rc.BaseURL = baseURLFlag
	}

	// Auto-refresh OAuth tokens when they are near/past expiry, unless the caller
	// supplied its own token by flag or env: then the profile's token isn't used,
	// so it isn't refreshed. If the refresh request fails, fall through with the
	// stale token and let the API return 401. If the refresh lock can't be taken
	// (held past refreshLockTimeout, or the config directory isn't writable),
	// return that error rather than refresh unserialized; if the config file
	// can't be written, return an error rather than spend a refresh token whose
	// replacement can't be saved.
	//
	// Validate the profile's endpoint before hitting the network: if an attacker-
	// supplied APIEndpoint ever made it into the config, we must not POST the
	// refresh token there just because a flag/env has since redirected rc.BaseURL
	// to a legitimate host.
	explicitToken := tokenFlag != "" || os.Getenv("OMNI_API_TOKEN") != ""
	if !explicitToken && profile != nil && refreshable(profile) {
		name := profileName
		if name == "" {
			name = cfg.DefaultProfile
		}
		token, err := refreshOAuthToken(name, profile)
		if err != nil {
			return nil, err
		}
		if token != "" {
			rc.Token = token
		}
	}

	// Validate
	if loadErr != nil && (rc.Token == "" || rc.BaseURL == "") {
		return nil, fmt.Errorf("loading config %s: %w", ConfigPath(), loadErr)
	}
	if rc.Token == "" {
		return nil, fmt.Errorf("no API token configured. Set OMNI_API_TOKEN, use --token, or run `omni config init`")
	}
	if rc.BaseURL == "" {
		return nil, fmt.Errorf("no API base URL configured. Set OMNI_BASE_URL, use --base-url, or run `omni config init`")
	}
	if err := ValidateEndpoint(rc.BaseURL); err != nil {
		return nil, err
	}

	return rc, nil
}

// Timeouts for the OAuth refresh. The lock wait outlasts the refresh request so
// a process waiting on a slow but healthy refresh doesn't give up early.
var (
	refreshLockTimeout    = 30 * time.Second
	refreshRequestTimeout = 20 * time.Second
)

// warnOut receives warnings that shouldn't fail the command.
var warnOut io.Writer = os.Stderr

// refreshOAuthToken returns the access token to use for the named profile,
// refreshing it when it is near/past expiry. It returns "" when the stored
// token should be used as-is (still valid, or the refresh failed).
//
// The server rotates refresh tokens and revokes the whole token family when
// one refresh token is presented twice, so two commands refreshing at once
// would log the user out. The refresh therefore runs under a file lock next to
// the config file, and re-reads the profile once it holds the lock: if another
// process already refreshed, its token is used and no request is sent. For the
// same reason it sends no request unless the config file can be written, so
// the rotated refresh token isn't lost.
func refreshOAuthToken(name string, profile *Profile) (string, error) {
	if profileToken(profile).Valid() {
		return "", nil
	}

	unlock, err := lockConfigForRefresh()
	if err != nil {
		return "", err
	}
	defer unlock()

	cfg, err := Load()
	if err != nil {
		return "", nil
	}
	latest, ok := cfg.Profiles[name]
	if !ok || !refreshable(&latest) {
		return "", nil
	}
	current := profileToken(&latest)
	if current.Valid() {
		return current.AccessToken, nil
	}

	// Holding the lock doesn't prove Save will succeed: once the lock file
	// exists, it can be locked in a read-only directory. Save rewrites the
	// existing config in place, so it needs only write permission on the file.
	f, err := os.OpenFile(ConfigPath(), os.O_WRONLY, 0)
	if err != nil {
		return "", fmt.Errorf("cannot save a refreshed OAuth token to %s (is the config file writable?): %w", ConfigPath(), err)
	}
	_ = f.Close()

	ctx, cancel := context.WithTimeout(oauth.Context(context.Background()), refreshRequestTimeout)
	defer cancel()
	refreshed, err := oauth.Config(latest.APIEndpoint, "").TokenSource(ctx, current).Token()
	if err != nil || refreshed.AccessToken == current.AccessToken {
		return "", nil
	}
	latest.AccessToken = refreshed.AccessToken
	latest.RefreshToken = refreshed.RefreshToken
	latest.TokenExpiresAt = refreshed.Expiry.Format(time.RFC3339)
	cfg.Profiles[name] = latest
	if err := Save(cfg); err != nil {
		// The server has already rotated the refresh token, so the one still on
		// disk is spent: the next command that presents it revokes the token
		// family. This command's token is valid, so warn rather than fail it.
		fmt.Fprintf(warnOut, "warning: could not save the refreshed OAuth token to %s (%v); the next command will need `omni config login`\n", ConfigPath(), err)
	}
	return refreshed.AccessToken, nil
}

// refreshable reports whether p's refresh token may be sent to its endpoint.
func refreshable(p *Profile) bool {
	return p.AuthMethod == "oauth" && p.RefreshToken != "" && ValidateEndpoint(p.APIEndpoint) == nil
}

func profileToken(p *Profile) *oauth2.Token {
	expiry, _ := time.Parse(time.RFC3339, p.TokenExpiresAt)
	return &oauth2.Token{
		AccessToken:  p.AccessToken,
		RefreshToken: p.RefreshToken,
		Expiry:       expiry,
	}
}

// lockConfigForRefresh takes the OAuth refresh lock, waiting up to
// refreshLockTimeout. The lock is a stable file beside the config that is
// never removed; the OS releases it if its process exits.
func lockConfigForRefresh() (func(), error) {
	path := ConfigPath() + ".lock"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("cannot create OAuth refresh lock %s (is the config directory writable?): %w", path, err)
	}
	lock := flock.New(path, flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), refreshLockTimeout)
	defer cancel()
	locked, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err == nil && !locked {
		err = ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("timed out after %s waiting for %s (held by another omni process)", refreshLockTimeout, path)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot create OAuth refresh lock %s (is the config directory writable?): %w", path, err)
	}
	return func() { _ = lock.Unlock() }, nil
}

// Update re-reads the config file, applies fn to it and saves the result,
// all under the lock token refreshes take, so a login can't interleave with
// a concurrent refresh and write back a refresh token the server has
// rotated out. A missing file starts from an empty config; a file that can't
// be read or parsed is an error rather than something to overwrite. fn's
// error aborts the save. Update returns the config it saved.
func Update(fn func(cfg *Config) error) (*Config, error) {
	unlock, err := lockConfigForRefresh()
	if err != nil {
		return nil, err
	}
	defer unlock()

	cfg, err := Load()
	switch {
	case errors.Is(err, os.ErrNotExist):
		cfg = &Config{Version: 1}
	case err != nil:
		return nil, fmt.Errorf("loading config %s: %w", ConfigPath(), err)
	}
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
	if err := fn(cfg); err != nil {
		return nil, err
	}
	if err := Save(cfg); err != nil {
		return nil, fmt.Errorf("saving config: %w", err)
	}
	return cfg, nil
}

// ValidateEndpoint reports whether url is safe to send API tokens or OAuth
// credentials to: it must be HTTPS and on an allowlisted Omni domain. Setting
// OMNI_CLI_DANGEROUSLY_ALLOW_INSECURE_REQUESTS=1 bypasses both checks.
func ValidateEndpoint(url string) error {
	if os.Getenv("OMNI_CLI_DANGEROUSLY_ALLOW_INSECURE_REQUESTS") != "" {
		return nil
	}
	if !strings.HasPrefix(url, "https://") {
		return fmt.Errorf("endpoint %q does not use HTTPS — refusing to send API token in plaintext. Set OMNI_CLI_DANGEROUSLY_ALLOW_INSECURE_REQUESTS=1 to override", url)
	}
	if !isAllowedHost(url) {
		return fmt.Errorf("endpoint %q is not a recognized Omni domain — refusing to send API token. Set OMNI_CLI_DANGEROUSLY_ALLOW_INSECURE_REQUESTS=1 to override", url)
	}
	return nil
}

// allowedDomains are the Omni domains the CLI will send API tokens to.
var allowedDomains = []string{
	".omniapp.co",
	".exploreomni.dev",
	".thundersalmon.com",
	".embed-omniapp.co",
	".embed-exploreomni.dev",
	".embed-thundersalmon.com",
}

// isAllowedHost checks whether the base URL's host is a recognized Omni domain.
func isAllowedHost(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, domain := range allowedDomains {
		if host == domain[1:] || strings.HasSuffix(host, domain) {
			return true
		}
	}
	return false
}

// Load reads the config file from the default location.
func Load() (*Config, error) {
	path := ConfigPath()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	return &cfg, nil
}

// Save writes the config file to the default location.
func Save(cfg *Config) error {
	path := ConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// configDir returns the omni-cli config directory following XDG conventions
// (like gh CLI): OMNI_CONFIG_DIR > XDG_CONFIG_HOME > ~/.config on Unix, %AppData% on Windows.
func configDir() string {
	if v := os.Getenv("OMNI_CONFIG_DIR"); v != "" {
		return v
	}
	if v := os.Getenv("XDG_CONFIG_HOME"); v != "" {
		return filepath.Join(v, "omni-cli")
	}
	if runtime.GOOS == "windows" {
		appData, _ := os.UserConfigDir() // %AppData%
		return filepath.Join(appData, "omni-cli")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "omni-cli")
}

// Dir returns the omni-cli config directory, where the config file and other
// per-user state live.
func Dir() string {
	return configDir()
}

// ConfigPath returns the path to the config file.
func ConfigPath() string {
	if v := os.Getenv("OMNI_CONFIG_PATH"); v != "" {
		return v
	}
	return filepath.Join(configDir(), "config.json")
}
