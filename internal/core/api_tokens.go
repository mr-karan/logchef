package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

const (
	// TokenPrefix is the prefix for all API tokens
	TokenPrefix = "logchef_"
	// TokenLength is the length of the random part of the token (32 characters)
	TokenLength = 32
	// TokenPrefixLength is the length of the prefix shown to users
	TokenPrefixLength = 8
)

var (
	// ErrAPITokenNotFound is returned when an API token is not found
	ErrAPITokenNotFound = errors.New("API token not found")
	// ErrInvalidToken is returned when a token format is invalid
	ErrInvalidToken = errors.New("invalid token format")
	// ErrTokenExpired is returned when a token has expired
	ErrTokenExpired = errors.New("token has expired")
)

// generateAPIToken generates a new API token with the format "logchef_<userID>_" + 32 random characters
func generateAPIToken(userID models.UserID) (string, error) {
	// Generate 16 random bytes (32 hex characters)
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("failed to generate random token: %w", err)
	}

	// Convert to hex and create token with user ID embedded
	randomPart := hex.EncodeToString(bytes)
	token := fmt.Sprintf("%s%d_%s", TokenPrefix, userID, randomPart)

	return token, nil
}

// hashAPIToken creates a SHA256 hash of the token with the configured secret
func hashAPIToken(token, secret string) string {
	hasher := sha256.New()
	hasher.Write([]byte(token + secret))
	return hex.EncodeToString(hasher.Sum(nil))
}

var validTokenScopes = map[models.TokenScope]struct{}{
	models.TokenScopeAll:               {},
	models.TokenScopeProfileRead:       {},
	models.TokenScopeProfileWrite:      {},
	models.TokenScopeTokensRead:        {},
	models.TokenScopeUsersRead:         {},
	models.TokenScopeTeamsRead:         {},
	models.TokenScopeTeamsWrite:        {},
	models.TokenScopeSourcesRead:       {},
	models.TokenScopeSourcesWrite:      {},
	models.TokenScopeLogsRead:          {},
	models.TokenScopeSavedQueriesRead:  {},
	models.TokenScopeSavedQueriesWrite: {},
	models.TokenScopeCollectionsRead:   {},
	models.TokenScopeCollectionsWrite:  {},
	models.TokenScopeAlertsRead:        {},
	models.TokenScopeAlertsWrite:       {},
	models.TokenScopeDashboardsRead:    {},
	models.TokenScopeDashboardsWrite:   {},
	models.TokenScopeQuerySharesRead:   {},
	models.TokenScopeQuerySharesWrite:  {},
	models.TokenScopeSettingsRead:      {},
	models.TokenScopeReportsRead:       {},
	models.TokenScopeReportsWrite:      {},
	models.TokenScopeSavedViewsRead:    {},
	models.TokenScopeSavedViewsWrite:   {},
	models.TokenScopeDestinationsRead:  {},
	models.TokenScopeDestinationsWrite: {},
	models.TokenScopeAuditRead:         {},
}

// retiredTokenScopes are scopes that no longer authorize any route (RFC 0012 S5).
// New tokens cannot request them; existing stored tokens keep working for their
// remaining scopes without migration.
var retiredTokenScopes = map[models.TokenScope]struct{}{
	models.TokenScopeTokensWrite:   {},
	models.TokenScopeUsersWrite:    {},
	models.TokenScopeSettingsWrite: {},
}

var readOnlyTokenScopes = []models.TokenScope{
	models.TokenScopeProfileRead,
	models.TokenScopeTokensRead,
	models.TokenScopeUsersRead,
	models.TokenScopeTeamsRead,
	models.TokenScopeSourcesRead,
	models.TokenScopeLogsRead,
	models.TokenScopeSavedQueriesRead,
	models.TokenScopeCollectionsRead,
	models.TokenScopeAlertsRead,
	models.TokenScopeDashboardsRead,
	models.TokenScopeQuerySharesRead,
	models.TokenScopeSettingsRead,
	models.TokenScopeReportsRead,
	models.TokenScopeSavedViewsRead,
	models.TokenScopeDestinationsRead,
}

// ReadOnlyTokenScopes returns the common read-only preset used by service tokens.
func ReadOnlyTokenScopes() []models.TokenScope {
	scopes := make([]models.TokenScope, len(readOnlyTokenScopes))
	copy(scopes, readOnlyTokenScopes)
	return scopes
}

// validateAPITokenCreation validates parameters for creating a new API token.
func validateAPITokenCreation(name string, scopes []models.TokenScope) ([]models.TokenScope, error) {
	if name == "" {
		return nil, &ValidationError{Field: "name", Message: "token name is required"}
	}
	if len(name) < 2 || len(name) > 100 {
		return nil, &ValidationError{Field: "name", Message: "token name must be between 2 and 100 characters"}
	}
	return validateTokenScopes(scopes)
}

func validateTokenScopes(scopes []models.TokenScope) ([]models.TokenScope, error) {
	if len(scopes) == 0 {
		return nil, &ValidationError{Field: "scopes", Message: "at least one token scope is required"}
	}

	normalized := make([]models.TokenScope, 0, len(scopes))
	seen := make(map[models.TokenScope]struct{}, len(scopes))
	for _, scope := range scopes {
		if _, retired := retiredTokenScopes[scope]; retired {
			return nil, &ValidationError{
				Field:   "scopes",
				Message: fmt.Sprintf("token scope %q has been retired; manage tokens, users, and settings in the web UI", scope),
			}
		}
		if _, ok := validTokenScopes[scope]; !ok {
			return nil, &ValidationError{Field: "scopes", Message: "invalid token scope"}
		}
		if _, ok := seen[scope]; ok {
			continue
		}
		seen[scope] = struct{}{}
		normalized = append(normalized, scope)
	}
	if _, ok := seen[models.TokenScopeAll]; ok {
		return []models.TokenScope{models.TokenScopeAll}, nil
	}
	return normalized, nil
}

// AuthorizeAPITokenCreation limits a child token to its parent's scopes and lifetime.
func AuthorizeAPITokenCreation(parent *models.APIToken, scopes []models.TokenScope, expiresAt *time.Time) error {
	normalized, err := validateTokenScopes(scopes)
	if err != nil {
		return err
	}
	if parent == nil {
		return errors.New("API token required to delegate a token")
	}
	principal := access.APITokenPrincipal(nil, parent)
	for _, scope := range normalized {
		if err := principal.Require(scope); err != nil {
			return errors.New("requested token scopes exceed the caller token's scopes")
		}
	}
	if parent.ExpiresAt != nil && (expiresAt == nil || expiresAt.After(*parent.ExpiresAt)) {
		return errors.New("token expiry must be set and no later than the caller token's expiry")
	}
	return nil
}

// CreateAPIToken creates a new API token for a user
func CreateAPIToken(ctx context.Context, db store.StoreOps, log *slog.Logger, authCfg *config.AuthConfig, userID models.UserID, name string, expiresAt *time.Time, scopes []models.TokenScope) (*models.CreateAPITokenResponse, error) {
	normalizedScopes, err := validateAPITokenCreation(name, scopes)
	if err != nil {
		return nil, err
	}

	// Verify user exists
	_, err = GetUser(ctx, db, userID)
	if err != nil {
		return nil, err
	}

	// Generate token
	token, err := generateAPIToken(userID)
	if err != nil {
		log.Error("failed to generate API token", "error", err, "user_id", userID)
		return nil, fmt.Errorf("failed to generate token: %w", err)
	}

	// Hash token with configured secret for secure storage
	tokenHash := hashAPIToken(token, authCfg.APITokenSecret)

	// Create prefix for display (first 12 characters)
	prefix := token
	if len(prefix) > 12 {
		prefix = prefix[:12] + "..."
	}

	// Save to database. The adapter owns scope serialization and null handling.
	tokenID, err := db.CreateAPIToken(ctx, &models.APIToken{
		UserID:    userID,
		Name:      name,
		TokenHash: tokenHash,
		Prefix:    prefix,
		ExpiresAt: expiresAt,
		Scopes:    normalizedScopes,
	})
	if err != nil {
		log.Error("failed to create API token in database", "error", err, "user_id", userID)
		return nil, fmt.Errorf("failed to create API token: %w", err)
	}

	// Get the created token
	apiToken, err := GetAPIToken(ctx, db, tokenID)
	if err != nil {
		log.Error("failed to retrieve created API token", "error", err, "token_id", tokenID)
		return nil, fmt.Errorf("failed to retrieve created token: %w", err)
	}

	log.Info("API token created successfully", "token_id", tokenID, "user_id", userID, "name", name)

	return &models.CreateAPITokenResponse{
		Token:    token,
		APIToken: apiToken,
	}, nil
}

// GetAPIToken retrieves an API token by ID
func GetAPIToken(ctx context.Context, db store.StoreOps, tokenID int) (*models.APIToken, error) {
	token, err := db.GetAPIToken(ctx, tokenID)
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return nil, ErrAPITokenNotFound
		}
		return nil, fmt.Errorf("error getting API token from database: %w", err)
	}
	return token, nil
}

// ListAPITokensForUser lists all API tokens for a specific user
func ListAPITokensForUser(ctx context.Context, db store.StoreOps, userID models.UserID) ([]*models.APIToken, error) {
	tokens, err := db.ListAPITokensForUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("error listing API tokens for user: %w", err)
	}
	return tokens, nil
}

// DeleteAPIToken deletes an API token by ID, ensuring the user owns it, and
// returns the deleted token. A token changes only its last-used time, so the
// read before the delete is the token that was deleted.
func DeleteAPIToken(ctx context.Context, db store.StoreOps, log *slog.Logger, userID models.UserID, tokenID int) (*models.APIToken, error) {
	// Verify the token exists and belongs to the user
	token, err := GetAPIToken(ctx, db, tokenID)
	if err != nil {
		return nil, err
	}

	if token.UserID != userID {
		return nil, ErrAPITokenNotFound // Don't reveal that token exists for security
	}

	// The delete reports a token that a concurrent request deleted first, so
	// only the request that deleted it records the deletion.
	if err := db.DeleteAPIToken(ctx, tokenID, userID); err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return nil, ErrAPITokenNotFound
		}
		log.Error("failed to delete API token", "error", err, "token_id", tokenID, "user_id", userID)
		return nil, fmt.Errorf("failed to delete API token: %w", err)
	}

	log.Info("API token deleted successfully", "token_id", tokenID, "user_id", userID)
	return token, nil
}

// AuthenticateAPIToken authenticates a token and returns the associated user
func AuthenticateAPIToken(ctx context.Context, db store.StoreOps, log *slog.Logger, authCfg *config.AuthConfig, token string) (*models.User, *models.APIToken, error) {
	// Validate basic token format
	if !hasTokenPrefix(token) {
		return nil, nil, ErrInvalidToken
	}

	// Hash the incoming token for lookup
	tokenHash := hashAPIToken(token, authCfg.APITokenSecret)

	// Direct lookup by token hash (very efficient with unique index)
	apiToken, err := db.GetAPITokenByHash(ctx, tokenHash)
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return nil, nil, ErrInvalidToken
		}
		return nil, nil, fmt.Errorf("failed to get token: %w", err)
	}

	// Check if token is expired (Expired is computed by the store on read)
	if apiToken.Expired {
		return nil, nil, ErrTokenExpired
	}

	// Get associated user
	user, err := GetUser(ctx, db, apiToken.UserID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get user for token: %w", err)
	}

	// Check if user is active
	if user.Status != models.UserStatusActive {
		return nil, nil, ErrInvalidToken
	}

	return user, apiToken, nil
}

// Helper functions

func hasTokenPrefix(token string) bool {
	if len(token) < len(TokenPrefix) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token[:len(TokenPrefix)]), []byte(TokenPrefix)) == 1
}
