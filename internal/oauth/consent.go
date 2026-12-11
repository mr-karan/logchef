package oauth

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"time"

	"github.com/zitadel/oidc/v3/pkg/op"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

var (
	// ErrRequestNotFound means the authorization request is unknown, expired,
	// or was decided by another user.
	ErrRequestNotFound = errors.New("authorization request not found or expired")
	// ErrRequestDecided means the request already has a decision.
	ErrRequestDecided = errors.New("authorization request already decided")
	// ErrGrantNotFound means the grant is not the user's or is already revoked.
	ErrGrantNotFound = errors.New("connected app not found")
	// ErrWritesDisabled means temporary OAuth write grants are disabled on this
	// server or for this client, so approving write scopes was refused.
	ErrWritesDisabled = errors.New("OAuth write access is disabled on this server or for this client")
)

// ScopeInfo is one scope with the text the consent screen shows.
type ScopeInfo struct {
	Scope       models.TokenScope `json:"scope"`
	Description string            `json:"description"`
}

// ConsentRequest is what the consent screen shows for a pending request.
type ConsentRequest struct {
	ID                   models.OAuthAuthRequestID `json:"id"`
	Client               ClientInfo                `json:"client"`
	Instance             string                    `json:"instance"`
	Resource             string                    `json:"resource"`
	ResourceKind         string                    `json:"resource_kind"`
	Scopes               []ScopeInfo               `json:"scopes"`
	WriteScopes          []ScopeInfo               `json:"write_scopes"`
	WriteGrantTTLSeconds int                       `json:"write_grant_ttl_seconds"`
	OfflineAccess        bool                      `json:"offline_access"`
	RedirectURI          string                    `json:"redirect_uri"`
	RedirectOrigin       string                    `json:"redirect_origin"`
	ExpiresAt            time.Time                 `json:"expires_at"`
}

// ConsentRequest returns a pending, unexpired request for the consent screen.
func (s *Server) ConsentRequest(ctx context.Context, id models.OAuthAuthRequestID) (*ConsentRequest, error) {
	req, err := s.pendingRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	readScopes, writeScopes := SplitScopes(req.Scopes)
	readInfos := make([]ScopeInfo, 0, len(readScopes))
	for _, scope := range readScopes {
		readInfos = append(readInfos, ScopeInfo{Scope: scope, Description: scopeDescriptions[scope]})
	}
	writeInfos := make([]ScopeInfo, 0, len(writeScopes))
	for _, scope := range writeScopes {
		writeInfos = append(writeInfos, ScopeInfo{Scope: scope, Description: scopeDescriptions[scope]})
	}
	return &ConsentRequest{
		ID:                   req.ID,
		Client:               s.ClientInfo(req.ClientID),
		Instance:             s.browserURL,
		Resource:             req.Resource,
		ResourceKind:         s.ResourceKind(req.Resource),
		Scopes:               readInfos,
		WriteScopes:          writeInfos,
		WriteGrantTTLSeconds: int(s.writeGrantTTL.Seconds()),
		OfflineAccess:        req.OfflineAccess,
		RedirectURI:          req.RedirectURI,
		RedirectOrigin:       redirectOrigin(req.RedirectURI),
		ExpiresAt:            req.ExpiresAt,
	}, nil
}

func redirectOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return raw
	}
	return u.Scheme + "://" + u.Host
}

func (s *Server) pendingRequest(ctx context.Context, id models.OAuthAuthRequestID) (*models.OAuthAuthRequest, error) {
	req, err := s.db.GetOAuthAuthRequest(ctx, id)
	if errors.Is(err, models.ErrNotFound) {
		return nil, ErrRequestNotFound
	}
	if err != nil {
		return nil, err
	}
	if !req.ExpiresAt.After(s.now()) {
		return nil, ErrRequestNotFound
	}
	if req.DecidedAt != nil {
		return nil, ErrRequestDecided
	}
	return req, nil
}

// Decision is a recorded consent decision.
type Decision struct {
	// RedirectURL is where the browser goes next: the client's redirect URI
	// with a code (approve) or access_denied (deny), with state and iss in
	// both cases.
	RedirectURL string
	// Request is the request as it was decided.
	Request *models.OAuthAuthRequest
	// Grant is the grant an approval created; nil for a denial.
	Grant *models.OAuthGrant
}

// Decide records user's decision on a pending request. approvedWriteScopes is
// intersected with the request's requested write scopes and LiveWriteScopes;
// passing an empty list approves a read-only grant. The decision, the grant
// and the authorization code are written in one transaction, and record, when
// set, runs last in it.
func (s *Server) Decide(ctx context.Context, id models.OAuthAuthRequestID, user *models.User, approve bool, approvedWriteScopes []models.TokenScope, record func(tx store.StoreOps, d *Decision) error) (*Decision, error) {
	req, err := s.pendingRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	now := s.now()

	var approval models.OAuthGrantApproval
	if approve {
		readScopes, requestedWrites := SplitScopes(req.Scopes)
		var grantedWrites []models.TokenScope
		for _, scope := range LiveWriteScopes {
			if slices.Contains(requestedWrites, scope) && slices.Contains(approvedWriteScopes, scope) {
				grantedWrites = append(grantedWrites, scope)
			}
		}
		if len(grantedWrites) > 0 {
			if !s.WriteAllowedForClient(ctx, req.ClientID) {
				return nil, ErrWritesDisabled
			}
			exp := now.Add(s.writeGrantTTL)
			approval = models.OAuthGrantApproval{
				ReadScopes:     readScopes,
				WriteScopes:    grantedWrites,
				WriteExpiresAt: &exp,
			}
		} else {
			approval = models.OAuthGrantApproval{
				ReadScopes: readScopes,
			}
		}
	}

	var decision *Decision
	err = s.db.WithTx(ctx, func(tx store.StoreOps) error {
		var err error
		if approve {
			decision, err = s.approve(ctx, tx, id, user, approval, now)
		} else {
			decision, err = s.deny(ctx, tx, req, user, now)
		}
		if err != nil {
			return err
		}
		if record != nil {
			return record(tx, decision)
		}
		return nil
	})
	if errors.Is(err, models.ErrNotFound) {
		return nil, ErrRequestDecided
	}
	if err != nil {
		return nil, err
	}
	return decision, nil
}

func (s *Server) deny(ctx context.Context, tx store.StoreOps, req *models.OAuthAuthRequest, user *models.User, now time.Time) (*Decision, error) {
	if err := tx.DenyOAuthAuthRequest(ctx, req.ID, user.ID, now); err != nil {
		return nil, err
	}
	return &Decision{
		RedirectURL: s.errorRedirectURL(req.RedirectURI, req.State, "access_denied", "The user denied the request"),
		Request:     req,
	}, nil
}

func (s *Server) approve(ctx context.Context, tx store.StoreOps, id models.OAuthAuthRequestID, user *models.User, approval models.OAuthGrantApproval, now time.Time) (*Decision, error) {
	grant, err := tx.ApproveOAuthAuthRequest(ctx, id, user.ID, approval, now)
	if err != nil {
		return nil, err
	}
	approved, err := tx.GetOAuthAuthRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	// The provider builds the code and the redirect; the code is stored
	// through tx, with the grant.
	location, err := op.BuildAuthResponseCallbackURL(ctx, &authRequest{req: approved}, txAuthorizer{Authorizer: s.provider, tx: tx, server: s})
	if err != nil {
		return nil, err
	}
	return &Decision{RedirectURL: withIssuer(location, s.issuer), Request: approved, Grant: grant}, nil
}

// txAuthorizer is the provider with a storage that saves authorization
// codes through a transaction.
type txAuthorizer struct {
	op.Authorizer
	tx     store.OAuthStore
	server *Server
}

func (a txAuthorizer) Storage() op.Storage {
	return txCodeStorage{Storage: a.Authorizer.Storage(), tx: a.tx, server: a.server}
}

type txCodeStorage struct {
	op.Storage
	tx     store.OAuthStore
	server *Server
}

func (s txCodeStorage) SaveAuthCode(ctx context.Context, id, code string) error {
	return s.tx.SaveOAuthAuthCode(ctx, models.OAuthAuthRequestID(id), s.server.hash(code), s.server.now().Add(authCodeTTL))
}

// ConnectedApp is one active grant, as the Connected-apps screen shows it.
type ConnectedApp struct {
	ID             models.OAuthGrantID `json:"id"`
	Client         ClientInfo          `json:"client"`
	Resource       string              `json:"resource"`
	ResourceKind   string              `json:"resource_kind"`
	Scopes         []models.TokenScope `json:"scopes"`
	WriteScopes    []models.TokenScope `json:"write_scopes"`
	WriteExpiresAt *time.Time          `json:"write_expires_at,omitempty"`
	OfflineAccess  bool                `json:"offline_access"`
	CreatedAt      time.Time           `json:"created_at"`
	LastUsedAt     *time.Time          `json:"last_used_at"`
}

// ConnectedApps lists the user's active grants, newest first. Only currently
// active (unexpired and policy-allowed) write scopes are returned in
// WriteScopes / WriteExpiresAt.
func (s *Server) ConnectedApps(ctx context.Context, userID models.UserID) ([]ConnectedApp, error) {
	grants, err := s.db.ListGrantsForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	apps := make([]ConnectedApp, 0, len(grants))
	for _, g := range grants {
		activeWrites, writeExp, _, _ := s.effectiveGrantWriteScopes(ctx, g, now)
		if activeWrites == nil {
			activeWrites = []models.TokenScope{}
		}
		apps = append(apps, ConnectedApp{
			ID:             g.ID,
			Client:         s.ClientInfo(g.ClientID),
			Resource:       g.Resource,
			ResourceKind:   s.ResourceKind(g.Resource),
			Scopes:         g.Scopes,
			WriteScopes:    activeWrites,
			WriteExpiresAt: writeExp,
			OfflineAccess:  g.OfflineAccess,
			CreatedAt:      g.CreatedAt,
			LastUsedAt:     g.LastUsedAt,
		})
	}
	return apps, nil
}

// RevokeConnectedApp revokes one of the user's grants and returns it. Its
// access and refresh tokens stop working on their next use. record, when
// set, runs last in the transaction of the revocation.
func (s *Server) RevokeConnectedApp(ctx context.Context, userID models.UserID, id models.OAuthGrantID, record func(tx store.StoreOps, grant *models.OAuthGrant) error) (*models.OAuthGrant, error) {
	var grant *models.OAuthGrant
	err := s.db.WithTx(ctx, func(tx store.StoreOps) error {
		var err error
		if grant, err = tx.RevokeGrant(ctx, id, userID, s.now()); err != nil {
			return err
		}
		if record != nil {
			return record(tx, grant)
		}
		return nil
	})
	if errors.Is(err, models.ErrNotFound) {
		return nil, ErrGrantNotFound
	}
	if err != nil {
		return nil, err
	}
	return grant, nil
}

// RevokeConnectedAppWrites clears temporary write scopes and write_expires_at
// on one of the user's grants while leaving the grant and its read scopes
// active. record, when set, runs last in the transaction.
func (s *Server) RevokeConnectedAppWrites(ctx context.Context, userID models.UserID, id models.OAuthGrantID, record func(tx store.StoreOps, before, after *models.OAuthGrant) error) (*models.OAuthGrant, error) {
	var after *models.OAuthGrant
	err := s.db.WithTx(ctx, func(tx store.StoreOps) error {
		before, updated, err := tx.RevokeGrantWrites(ctx, id, userID)
		if err != nil {
			return err
		}
		after = updated
		if record != nil {
			return record(tx, before, updated)
		}
		return nil
	})
	if errors.Is(err, models.ErrNotFound) {
		return nil, ErrGrantNotFound
	}
	if err != nil {
		return nil, err
	}
	return after, nil
}
