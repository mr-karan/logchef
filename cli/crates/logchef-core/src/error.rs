use serde::{Deserialize, Serialize};
use thiserror::Error;

/// One matching object returned when an identifier lookup by name is ambiguous.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct IdentifierCandidate {
    pub id: i64,
    pub name: String,
}

#[derive(Error, Debug)]
pub enum Error {
    #[error("Configuration error: {0}")]
    Config(String),

    /// The saved credential is missing, expired, revoked or rejected. `fix`
    /// is the command that signs in again. Data commands report this instead
    /// of opening a browser.
    #[error("{reason}. To fix: {fix}")]
    AuthRequired { reason: String, fix: String },

    #[error("API error: {message}")]
    Api {
        status: Option<u16>,
        message: String,
        /// The server's `error_type` from `ApiErrorResponse`, when present,
        /// or [`INSUFFICIENT_SCOPE`] when the client read a 403 as a missing
        /// scope. Used to select an actionable CLI hint (see
        /// `ui::hint_for_error`).
        error_type: Option<String>,
        /// Optional approval ID returned by the server for approval-gated writes.
        approval_id: Option<String>,
        /// Optional approval URL returned by the server for approval-gated writes.
        approval_url: Option<String>,
    },

    /// Local lookup by name matched zero objects (exit 5 under output v2).
    #[error("{message}")]
    NotFound { message: String },

    /// Local lookup by name matched more than one object (exit 6 under output v2).
    #[error("{message}")]
    AmbiguousIdentifier {
        candidates: Vec<IdentifierCandidate>,
        message: String,
    },

    /// Local input or schema validation error (exit 7 under output v2).
    #[error("{0}")]
    InvalidInput(String),

    #[error("Network error: {0}")]
    Network(#[from] reqwest::Error),

    #[error("Invalid URL: {0}")]
    InvalidUrl(#[from] url::ParseError),

    #[error("JSON error: {0}")]
    Json(#[from] serde_json::Error),

    #[error("IO error: {0}")]
    Io(#[from] std::io::Error),

    #[error("OAuth error: {0}")]
    OAuth(String),

    /// The authorization server sent `error=` to the loopback callback.
    #[error("Sign-in was not completed: {error}{}", .description.as_deref().map(|d| format!(" ({d})")).unwrap_or_default())]
    OAuthRedirect {
        error: String,
        description: Option<String>,
    },

    #[error("Timeout waiting for authentication")]
    AuthTimeout,

    #[error("User cancelled authentication")]
    AuthCancelled,

    #[error("{0}")]
    Other(String),
}

pub type Result<T> = std::result::Result<T, Error>;

/// The `error_type` of a 403 for a missing scope, named after the RFC 6750
/// error code. Its message already says how to get a credential with it.
pub const INSUFFICIENT_SCOPE: &str = "insufficient_scope";

/// The `error_type` of a 403 when an OAuth sign-in's temporary write grant has
/// expired.
pub const WRITE_GRANT_EXPIRED: &str = "write_grant_expired";

/// The `error_type` of a 403 when an OAuth grant tries to attach or mutate an
/// alert rule with an outside notification destination.
pub const OUTBOUND_APPROVAL_REQUIRED: &str = "outbound_approval_required";

/// The `error_type` of a 403 when an OAuth grant action requires per-action
/// human approval.
pub const APPROVAL_REQUIRED: &str = "approval_required";

/// The `error_type` of a 401/403 when a human-only route requires a browser
/// session rather than a bearer token.
pub const SESSION_REQUIRED: &str = "session_required";

/// The `error_type` of a 429 when an OAuth grant exceeds its pending approval cap.
pub const TOO_MANY_PENDING_APPROVALS: &str = "too_many_pending_approvals";

/// The `error_type` of a 403 when mutating a config-managed resource.
pub const MANAGED_RESOURCE: &str = "ManagedResourceError";

/// The `error_type` of a 409 when an idempotency key was reused with a
/// different request payload.
pub const IDEMPOTENCY_CONFLICT: &str = "idempotency_conflict";

/// The `error_type` of a 409 when another request with the same idempotency key
/// is still executing.
pub const IDEMPOTENCY_IN_PROGRESS: &str = "idempotency_in_progress";

impl Error {
    pub fn config(msg: impl Into<String>) -> Self {
        Self::Config(msg.into())
    }

    /// An auth error whose fix is signing in again to a saved context.
    pub fn auth_required(context: &str, reason: impl Into<String>) -> Self {
        Self::AuthRequired {
            reason: reason.into(),
            fix: format!("logchef auth --context {}", shell_quote(context)),
        }
    }

    pub fn api(status: Option<u16>, msg: impl Into<String>) -> Self {
        Self::Api {
            status,
            message: msg.into(),
            error_type: None,
            approval_id: None,
            approval_url: None,
        }
    }

    pub fn api_with_type(
        status: Option<u16>,
        msg: impl Into<String>,
        error_type: Option<String>,
    ) -> Self {
        Self::Api {
            status,
            message: msg.into(),
            error_type,
            approval_id: None,
            approval_url: None,
        }
    }

    pub fn api_detailed(
        status: Option<u16>,
        msg: impl Into<String>,
        error_type: Option<String>,
        approval_id: Option<String>,
        approval_url: Option<String>,
    ) -> Self {
        Self::Api {
            status,
            message: msg.into(),
            error_type,
            approval_id,
            approval_url,
        }
    }

    pub fn not_found(message: impl Into<String>) -> Self {
        Self::NotFound {
            message: message.into(),
        }
    }

    pub fn ambiguous_identifier(
        candidates: Vec<IdentifierCandidate>,
        message: impl Into<String>,
    ) -> Self {
        Self::AmbiguousIdentifier {
            candidates,
            message: message.into(),
        }
    }

    pub fn invalid_input(msg: impl Into<String>) -> Self {
        Self::InvalidInput(msg.into())
    }

    /// A 403 for a missing scope, whose message names the fix.
    pub fn is_scope_denied(&self) -> bool {
        matches!(self, Self::Api { error_type: Some(kind), .. } if kind == INSUFFICIENT_SCOPE)
    }

    /// A 403 caused by OAuth scope, write-grant expiry, or outbound guard policy
    /// whose error message already explains the fix.
    pub fn is_oauth_policy_denied(&self) -> bool {
        matches!(
            self,
            Self::Api { error_type: Some(kind), .. }
                if kind == INSUFFICIENT_SCOPE
                    || kind == WRITE_GRANT_EXPIRED
                    || kind == OUTBOUND_APPROVAL_REQUIRED
        )
    }

    pub fn oauth(msg: impl Into<String>) -> Self {
        Self::OAuth(msg.into())
    }

    pub fn other(msg: impl Into<String>) -> Self {
        Self::Other(msg.into())
    }
}

/// Quotes a value for POSIX shells only when it needs quoting, so the common
/// case (`logchef auth --context prod`) stays easy to read and copy.
pub fn shell_quote(value: &str) -> String {
    let plain = !value.is_empty()
        && !value.starts_with('-')
        && value
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, '.' | '_' | '-' | ':' | '/'));
    if plain {
        value.to_string()
    } else {
        format!("'{}'", value.replace('\'', "'\\''"))
    }
}
