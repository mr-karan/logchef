// Package oauth is Logchef's OAuth 2.1 authorization server. It wraps the
// ZITADEL op provider with Logchef policy: static public clients, S256-only
// PKCE, one fixed resource per client (RFC 8707), read scopes plus temporary
// step-up write scopes, RFC 9207 issuer identification, and storage in the
// metadata store. It also authenticates the opaque access tokens it issues for
// the /api and /mcp resource servers.
package oauth

import (
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/zitadel/oidc/v3/pkg/op"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// Lifetimes from planner section 3.6.
const (
	authRequestTTL  = 10 * time.Minute
	authCodeTTL     = 2 * time.Minute
	accessTokenTTL  = 10 * time.Minute
	refreshTokenTTL = 30 * 24 * time.Hour
)

// HKDF labels. Changing either one invalidates every stored hash or every
// issued token.
const (
	hashKeyLabel   = "logchef-oauth-v1"
	cryptoKeyLabel = "logchef-oauth-crypto-v1"
)

// Endpoint paths, relative to the issuer.
const (
	AuthorizePath = "/oauth/authorize"
	TokenPath     = "/oauth/token" //nolint:gosec // G101: an endpoint path, not a credential
	RevokePath    = "/oauth/revoke"
	// ConsentPath is the SPA page that shows a pending request.
	ConsentPath = "/oauth/consent"
	// AuthorizationServerMetadataPath is the RFC 8414 metadata document.
	AuthorizationServerMetadataPath = "/.well-known/oauth-authorization-server"
	// ProtectedResourceMetadataPath is the RFC 9728 document for /mcp.
	ProtectedResourceMetadataPath = "/.well-known/oauth-protected-resource/mcp"
)

// Resource is a protected resource that an access token is issued for.
type Resource int

const (
	// ResourceAPI is the REST API under /api, used by the CLI.
	ResourceAPI Resource = iota + 1
	// ResourceMCP is the MCP endpoint, used by MCP hosts.
	ResourceMCP
)

// Server is the authorization server. Build it with New.
type Server struct {
	issuer string
	origin string
	// browserURL is where browsers reach Logchef: the advertised
	// authorization endpoint and the consent page. It equals issuer unless
	// server.browser_url is set.
	browserURL    string
	browserOrigin string
	consentURL    string
	apiResource   string
	mcpResource   string
	allowWrites   bool
	writeGrantTTL time.Duration
	db            store.Store

	clientsMu sync.RWMutex
	clients   map[models.OAuthClientID]*client

	policyMu       sync.Mutex
	cachedPolicy   writePolicy
	cachedPolicyAt time.Time
	policyCached   bool

	clockMu sync.RWMutex
	nowFn   func() time.Time

	hashKey  models.OAuthHashKey
	crypto   op.Crypto
	provider *op.Provider
	audit    *audit.Recorder
	log      *slog.Logger
}

// New builds the authorization server from the validated configuration. The
// caller must only call it when cfg.Auth.OAuth.Enabled is true.
func New(cfg *config.Config, db store.Store, rec *audit.Recorder, log *slog.Logger) (*Server, error) {
	issuer := cfg.Server.PublicURL
	u, err := url.Parse(issuer)
	if err != nil {
		return nil, fmt.Errorf("parsing server.public_url: %w", err)
	}
	browserURL := cmp.Or(cfg.Server.BrowserURL, issuer)
	b, err := url.Parse(browserURL)
	if err != nil {
		return nil, fmt.Errorf("parsing server.browser_url: %w", err)
	}
	consentURL := browserURL + ConsentPath + "?request="
	hashKey, err := deriveKey(cfg.Auth.APITokenSecret, hashKeyLabel)
	if err != nil {
		return nil, err
	}
	cryptoKey, err := deriveKey(cfg.Auth.APITokenSecret, cryptoKeyLabel)
	if err != nil {
		return nil, err
	}
	signingKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generating ID-token signing key: %w", err)
	}

	s := &Server{
		issuer:        issuer,
		origin:        u.Scheme + "://" + u.Host,
		browserURL:    browserURL,
		browserOrigin: b.Scheme + "://" + b.Host,
		consentURL:    consentURL,
		apiResource:   issuer + "/api",
		mcpResource:   issuer + "/mcp",
		allowWrites:   cfg.Auth.OAuth.WritesAllowed(),
		writeGrantTTL: cfg.Auth.OAuth.EffectiveWriteGrantTTL(),
		db:            db,
		clients:       newClients(cfg.Auth.OAuth, issuer, consentURL),
		hashKey:       models.OAuthHashKey(hashKey),
		// AES-GCM only. ZITADEL's default crypto also decrypts the legacy,
		// unauthenticated AES-CFB format (dependency audit F3).
		crypto: op.NewAES256GCMCrypto(cryptoKey, ""),
		audit:  rec,
		log:    log.With("component", "oauth"),
	}

	opts := []op.Option{
		op.WithCrypto(s.crypto),
		op.WithCustomAuthEndpoint(op.NewEndpoint(AuthorizePath)),
		op.WithCustomTokenEndpoint(op.NewEndpoint(TokenPath)),
		op.WithCustomRevocationEndpoint(op.NewEndpoint(RevokePath)),
	}
	if u.Scheme == "http" {
		// Config validation allows http only for a loopback public_url.
		opts = append(opts, op.WithAllowInsecure())
	}
	provider, err := op.NewProvider(&op.Config{
		CryptoKey:             cryptoKey,
		CodeMethodS256:        true,
		GrantTypeRefreshToken: true,
		SupportedScopes:       scopeStrings(allSupportedScopes(true), true),
	}, &storage{server: s, signingKey: signingKey}, op.StaticIssuer(issuer), opts...)
	if err != nil {
		return nil, fmt.Errorf("creating OAuth provider: %w", err)
	}
	s.provider = provider
	return s, nil
}

// Issuer returns the issuer identifier, which is server.public_url.
func (s *Server) Issuer() string { return s.issuer }

// IssuerOrigin returns the scheme and host of the issuer, the machine origin
// that serves /mcp.
func (s *Server) IssuerOrigin() string { return s.origin }

// BrowserOrigin returns the origin of the browser URL. Session-only routes
// that change state require the browser Origin header to equal it.
func (s *Server) BrowserOrigin() string { return s.browserOrigin }

// WriteGrantTTL returns the configured TTL for temporary write grants.
func (s *Server) WriteGrantTTL() time.Duration { return s.writeGrantTTL }

// SetClock overrides the server's clock, intended for deterministic tests.
func (s *Server) SetClock(fn func() time.Time) {
	s.clockMu.Lock()
	s.nowFn = fn
	s.clockMu.Unlock()
}

func (s *Server) now() time.Time {
	s.clockMu.RLock()
	fn := s.nowFn
	s.clockMu.RUnlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

// registerDynamicClient registers an in-memory dynamically-classified client.
// Logchef has no HTTP dynamic client registration endpoint in P3; this exists
// so tests can exercise the oauth.allow_dcr_writes switch and dynamic-client
// consent/audit paths without adding DCR.
func (s *Server) registerDynamicClient(id models.OAuthClientID, name string, resource Resource, redirectURIs []string) {
	s.clientsMu.Lock()
	s.clients[id] = &client{
		info: ClientInfo{
			ID:             id,
			Name:           name,
			Kind:           ClientDynamic,
			Classification: ClientClassDynamic,
		},
		redirectURIs: slices.Clone(redirectURIs),
		resource:     s.resourceURL(resource),
		consentURL:   s.consentURL,
	}
	s.clientsMu.Unlock()
}

func (s *Server) clientByID(id models.OAuthClientID) (*client, bool) {
	s.clientsMu.RLock()
	c, ok := s.clients[id]
	s.clientsMu.RUnlock()
	return c, ok
}

func (s *Server) resourceURL(r Resource) string {
	if r == ResourceMCP {
		return s.mcpResource
	}
	return s.apiResource
}

// ResourceKind names a resource identifier for display: "api" or "mcp".
func (s *Server) ResourceKind(resource string) string {
	switch resource {
	case s.apiResource:
		return "api"
	case s.mcpResource:
		return "mcp"
	}
	return "unknown"
}

// ClientInfo describes a client, including one removed from config.
func (s *Server) ClientInfo(id models.OAuthClientID) ClientInfo {
	if c, ok := s.clientByID(id); ok {
		return c.info
	}
	return ClientInfo{ID: id, Name: string(id), Kind: ClientUnknown, Classification: ClientClassUnknown}
}

func (s *Server) hash(secret string) models.OAuthSecretHash {
	return models.HashOAuthSecret(s.hashKey, secret)
}

func deriveKey(secret, label string) ([32]byte, error) {
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, label, 32)
	if err != nil {
		return [32]byte{}, fmt.Errorf("deriving OAuth key: %w", err)
	}
	return [32]byte(key), nil
}

// randomID returns 256 random bits, base64url encoded (43 characters).
func randomID() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
