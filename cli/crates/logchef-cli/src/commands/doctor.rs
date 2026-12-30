use anyhow::{Context, Result};
use clap::Args;
use logchef_core::Config;
use logchef_core::api::Client;
use logchef_core::auth::API_TOKENS_PAGE;
use logchef_core::config::{Context as CtxConfig, ContextAuth, ExtraHeaders, OAuthCredential};
use logchef_core::timerange::{parse_timezone, resolve_timezone};
use serde::Serialize;
use std::io::IsTerminal;

use crate::cli::{GlobalArgs, OutputVersion};
use crate::commands::{select_source_id, select_team_id};
use crate::session::{self, ResolvedContext};

const CLI_VERSION: &str = env!("CARGO_PKG_VERSION");

#[derive(Args)]
#[command(
    long_about = "Run a one-shot health check of your Logchef setup: config file, \
current context, server reachability (GET /api/v1/meta), CLI auth availability, \
token validity, and whether your default team/source actually resolve.\n\n\
Each line is ✓ (ok), ⚠ (warning), or ✗ (problem); every warning/problem prints \
an actionable `→` fix. Exits 0 when there are no ✗ (warnings are fine), 1 otherwise. \
Network checks degrade gracefully when there's no server or token configured.",
    after_help = "EXAMPLES:
  # Human-readable health report
  logchef doctor

  # Machine-readable checks for scripts/CI
  logchef doctor --json | jq '.[] | select(.status == \"fail\")'

  # Diagnose a specific server without switching contexts
  logchef doctor --server https://logs.example.com"
)]
pub struct DoctorArgs {
    /// Emit the checks as a JSON array of {check, status, detail, hint}.
    #[arg(long)]
    json: bool,
}

#[derive(Clone, Copy, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum Status {
    Ok,
    Warn,
    Fail,
}

impl Status {
    pub(crate) fn glyph(self) -> &'static str {
        match self {
            Status::Ok => "✓",
            Status::Warn => "⚠",
            Status::Fail => "✗",
        }
    }

    /// ANSI color for the glyph, applied only on a TTY.
    fn color(self) -> &'static str {
        match self {
            Status::Ok => "\x1b[32m",   // green
            Status::Warn => "\x1b[33m", // yellow
            Status::Fail => "\x1b[31m", // red
        }
    }
}

#[derive(Serialize)]
pub(crate) struct Check {
    pub(crate) check: String,
    pub(crate) status: Status,
    pub(crate) detail: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) hint: Option<String>,
}

impl Check {
    fn ok(check: &str, detail: impl Into<String>) -> Self {
        Self {
            check: check.into(),
            status: Status::Ok,
            detail: detail.into(),
            hint: None,
        }
    }

    fn warn(check: &str, detail: impl Into<String>, hint: impl Into<String>) -> Self {
        Self {
            check: check.into(),
            status: Status::Warn,
            detail: detail.into(),
            hint: Some(hint.into()),
        }
    }

    fn fail(check: &str, detail: impl Into<String>, hint: impl Into<String>) -> Self {
        Self {
            check: check.into(),
            status: Status::Fail,
            detail: detail.into(),
            hint: Some(hint.into()),
        }
    }
}

pub async fn run(args: DoctorArgs, global: GlobalArgs) -> Result<()> {
    finish(collect_checks(&global).await.checks, args.json)
}

/// Results of a doctor run, without any printing.
pub(crate) struct Diagnosis {
    pub(crate) checks: Vec<Check>,
    /// Whether the server offers Logchef OAuth sign-in. `None` when the
    /// server's metadata could not be read.
    pub(crate) oauth_enabled: Option<bool>,
}

/// Runs every doctor check and returns the results without printing.
pub(crate) async fn collect_checks(global: &GlobalArgs) -> Diagnosis {
    let mut checks = Vec::new();
    let mut oauth_enabled = None;

    let config = Config::load();

    // ---- Config file & context -------------------------------------------
    let config = match config {
        Ok(config) => {
            let path = Config::config_path()
                .map(|p| p.display().to_string())
                .unwrap_or_else(|_| "(unknown)".to_string());
            let exists = Config::config_path().map(|p| p.exists()).unwrap_or(false);
            if exists {
                checks.push(Check::ok("Config file", path));
            } else {
                checks.push(Check::warn(
                    "Config file",
                    format!("{} (not created yet)", path),
                    "run `logchef auth --server <url>` to create it",
                ));
            }
            config
        }
        Err(err) => {
            checks.push(Check::fail(
                "Config file",
                format!("failed to load: {}", err),
                "check the file is valid JSON, or remove it to start fresh",
            ));
            return Diagnosis {
                checks,
                oauth_enabled,
            };
        }
    };

    // Resolve the context to inspect: --context, then --server, then current.
    let resolved = session::resolve(&config, global).ok();

    match &resolved {
        Some(r) => checks.push(Check::ok("Context", r.name.clone())),
        None => checks.push(Check::fail(
            "Context",
            "no context configured",
            "run `logchef auth --server <url>` to sign in",
        )),
    }

    let effective_tz = resolve_timezone(
        resolved
            .as_ref()
            .and_then(|r| r.ctx.defaults.timezone.as_deref()),
    );
    let tz_check = match resolved
        .as_ref()
        .and_then(|r| r.ctx.defaults.timezone.clone())
    {
        Some(tz) if parse_timezone(&tz).is_some() => Check::ok("Timezone", tz),
        Some(tz) => {
            let context = resolved.as_ref().map_or("", |r| r.name.as_str());
            Check::warn(
                "Timezone",
                format!("'{}' is not a valid IANA zone, using {}", tz, effective_tz),
                format!(
                    "switch to context {:?} with `logchef config use`, then `logchef config set timezone <IANA name>`, e.g. Asia/Kolkata",
                    context
                ),
            )
        }
        None => Check::ok("Timezone", format!("{} (detected, not set)", effective_tz)),
    };
    checks.push(tz_check);

    // ---- Server ----------------------------------------------------------
    let server_url = resolved.as_ref().map(|r| r.ctx.server_url.clone());
    let saved_auth = resolved.as_ref().and_then(|r| r.ctx.auth.clone());
    let token_present = global.token.is_some() || saved_auth.is_some();

    let Some(server_url) = server_url else {
        checks.push(Check::fail(
            "Server URL",
            "not configured",
            "run `logchef auth --server <url>`",
        ));
        // No server → the remaining network checks can't run.
        checks.push(Check::warn(
            "Server reachable",
            "skipped (no server configured)",
            "configure a server first",
        ));
        checks.push(Check::warn(
            "Auth token",
            "skipped (no server configured)",
            "configure a server, then run `logchef auth`",
        ));
        return Diagnosis {
            checks,
            oauth_enabled,
        };
    };
    checks.push(Check::ok("Server URL", server_url.clone()));

    let client = match build_client(resolved.as_ref(), global, &server_url, token_present) {
        Ok(client) => client,
        Err(err) => {
            checks.push(Check::fail(
                "Server reachable",
                format!("could not build HTTP client: {}", err),
                "check the server URL is a valid http(s) URL",
            ));
            return Diagnosis {
                checks,
                oauth_enabled,
            };
        }
    };

    // Reachability + auth availability via GET /api/v1/meta.
    let meta = client.get_meta().await;
    match &meta {
        Ok(meta) => {
            checks.push(Check::ok(
                "Server reachable",
                format!("Logchef {}", meta.data.version),
            ));
            oauth_enabled = Some(meta.data.oauth_issuer.is_some());
            match &meta.data.oauth_issuer {
                Some(issuer) => {
                    checks.push(Check::ok("CLI auth", format!("Logchef OAuth ({issuer})")))
                }
                None => checks.push(Check::warn(
                    "CLI auth",
                    "server does not offer Logchef OAuth sign-in",
                    format!(
                        "upgrade the server and enable auth.oauth, or use an API token (--token \
                         or LOGCHEF_AUTH_TOKEN). Create one under {API_TOKENS_PAGE}"
                    ),
                )),
            }
            // The CLI (0.x) and server (2.x) are versioned independently, so
            // the numbers are reported, not compared. The update notifier
            // flags an outdated CLI against the latest cli-v* release.
            checks.push(Check::ok(
                "Version",
                format!("CLI {}, server {}", CLI_VERSION, meta.data.version),
            ));
        }
        Err(err) => {
            checks.push(Check::fail(
                "Server reachable",
                format!("GET /api/v1/meta failed: {}", err),
                "check connectivity and the server URL",
            ));
        }
    }

    // ---- Auth ------------------------------------------------------------
    let pat_expiry = match &saved_auth {
        Some(ContextAuth::Pat { expires_at, .. }) => *expires_at,
        _ => None,
    };
    let expiry = applicable_expiry(global.token.is_some(), pat_expiry);
    let oauth_saved = global.token.is_none() && matches!(saved_auth, Some(ContextAuth::OAuth(_)));
    if !token_present {
        checks.push(Check::fail(
            "Auth token",
            "not set",
            "run `logchef auth` (or pass --token)",
        ));
    } else if let Some(expiry) = expiry {
        if expiry < chrono::Utc::now() {
            checks.push(Check::fail(
                "Auth token",
                format!(
                    "expired {}",
                    expiry.to_rfc3339_opts(chrono::SecondsFormat::Secs, true)
                ),
                "run `logchef auth` to sign in again",
            ));
        } else {
            checks.push(Check::ok(
                "Auth token",
                format!(
                    "valid until {}",
                    expiry.to_rfc3339_opts(chrono::SecondsFormat::Secs, true)
                ),
            ));
        }
    } else if oauth_saved {
        checks.push(Check::ok(
            "Auth token",
            "Logchef OAuth (renewed automatically)",
        ));
    } else {
        checks.push(Check::ok("Auth token", "set"));
    }

    // Validate identity via GET /api/v1/me when we have a token and the server
    // answered meta (avoids a guaranteed-failing call on an unreachable host).
    if token_present && meta.is_ok() {
        match client.get_me().await {
            Ok(me) => {
                checks.push(Check::ok(
                    "Identity",
                    format!("{} ({})", me.user.email, me.user.role),
                ));
                if let Some(auth) = &me.auth
                    && auth.method == "oauth"
                {
                    if !auth.write_scopes.is_empty() {
                        let exp = auth
                            .write_expires_at
                            .map(|ts| {
                                format!(
                                    " (expires {})",
                                    ts.to_rfc3339_opts(chrono::SecondsFormat::Secs, true)
                                )
                            })
                            .unwrap_or_default();
                        checks.push(Check::ok(
                            "Write access",
                            format!("{}{}", auth.write_scopes.join(", "), exp),
                        ));
                    } else if !auth.expired_write_scopes.is_empty() {
                        let areas: Vec<&str> = auth
                            .expired_write_scopes
                            .iter()
                            .map(|s| {
                                logchef_core::auth::write_area_for_scope(s).unwrap_or(s.as_str())
                            })
                            .collect();
                        checks.push(Check::warn(
                            "Write access",
                            format!("expired ({})", auth.expired_write_scopes.join(", ")),
                            format!(
                                "run `logchef auth --allow-writes {}` to grant temporary write access",
                                areas.join(",")
                            ),
                        ));
                    } else {
                        checks.push(Check::ok("Write access", "none (read-only)"));
                    }
                }
            }
            Err(err) => checks.push(Check::fail(
                "Identity",
                format!("GET /api/v1/me failed: {}", err),
                "token may be invalid — run `logchef auth`",
            )),
        }
    }

    if let (Some(ContextAuth::OAuth(credential)), Some(resolved), true) =
        (&saved_auth, &resolved, oauth_saved && meta.is_ok())
    {
        checks.push(scope_check(credential, &resolved.ctx.headers, &resolved.name).await);
    }

    // ---- Defaults --------------------------------------------------------
    // Only meaningful when authenticated and the server is up.
    let can_resolve = token_present && meta.is_ok();
    check_defaults(
        &client,
        resolved.as_ref().map(|r| &r.ctx),
        can_resolve,
        global.output_version,
        &mut checks,
    )
    .await;

    Diagnosis {
        checks,
        oauth_enabled,
    }
}

/// Compares the scopes of a saved sign-in with the read scopes the server
/// offers. A sign-in made before the server added a scope lacks it, and only
/// a new sign-in grants it.
async fn scope_check(credential: &OAuthCredential, headers: &ExtraHeaders, context: &str) -> Check {
    match logchef_core::auth::missing_read_scopes(credential, headers).await {
        Ok(missing) if missing.is_empty() => {
            Check::ok("OAuth scopes", "every read scope the server offers")
        }
        Ok(missing) => Check::fail(
            "OAuth scopes",
            format!("this sign-in does not grant {}", missing.join(", ")),
            format!(
                "run `logchef auth --context {}` to sign in again and grant them",
                logchef_core::error::shell_quote(context)
            ),
        ),
        Err(err) => Check::warn(
            "OAuth scopes",
            format!("could not read the scopes the server offers: {err}"),
            "check connectivity, then re-run `logchef doctor`",
        ),
    }
}

/// A `--token` override replaces the saved token, so the saved expiry must
/// not apply to it.
fn applicable_expiry(
    token_overridden: bool,
    saved_expiry: Option<chrono::DateTime<chrono::Utc>>,
) -> Option<chrono::DateTime<chrono::Utc>> {
    if token_overridden { None } else { saved_expiry }
}

/// A client with the credential `session::client_for` would use, or none
/// when nothing is saved, so the meta check still runs.
fn build_client(
    resolved: Option<&ResolvedContext>,
    global: &GlobalArgs,
    server_url: &str,
    token_present: bool,
) -> Result<Client> {
    match resolved {
        Some(resolved) if token_present => session::client_for(resolved, global, 15),
        _ => Ok(Client::with_headers(
            server_url,
            15,
            resolved.map_or_else(ExtraHeaders::default, |r| r.ctx.headers.clone()),
        )?),
    }
}

async fn check_defaults(
    client: &Client,
    ctx: Option<&CtxConfig>,
    can_resolve: bool,
    output_version: OutputVersion,
    checks: &mut Vec<Check>,
) {
    let Some(ctx) = ctx else {
        return;
    };
    let default_team = ctx.defaults.team_with_env();
    let default_source = ctx.defaults.source_with_env();

    let Some(team) = default_team else {
        checks.push(Check::warn(
            "Default team",
            "not set",
            "set one with `logchef config set team <id|name>` to drop -t",
        ));
        // Source without a team can't be resolved; note it.
        if default_source.is_some() {
            checks.push(Check::warn(
                "Default source",
                "set, but no default team to resolve it against",
                "also set a default team",
            ));
        } else {
            checks.push(Check::warn(
                "Default source",
                "not set",
                "set one with `logchef config set source <id|name>` to drop -S",
            ));
        }
        return;
    };

    if !can_resolve {
        checks.push(Check::warn(
            "Default team",
            format!("{} (not verified — server/auth unavailable)", team),
            "resolve once the server is reachable and you're signed in",
        ));
        return;
    }

    // Resolve the team against the live list.
    let teams = match client.list_teams().await {
        Ok(teams) => teams,
        Err(err) => {
            checks.push(Check::fail(
                "Default team",
                format!("could not list teams: {}", err),
                "check auth/connectivity",
            ));
            return;
        }
    };
    let team_id = match parse_id(&team) {
        Some(id) if teams.iter().any(|t| t.id == id) => Ok(id),
        Some(_) => Err(format!("'{}' not found among your teams", team)),
        None => select_team_id(&teams, &team, output_version).map_err(|err| err.to_string()),
    };
    let team_id = match team_id {
        Ok(id) => id,
        Err(detail) => {
            checks.push(Check::fail(
                "Default team",
                detail,
                "pick one from `logchef teams`, then `logchef config set team <id|name>`",
            ));
            return;
        }
    };
    checks.push(Check::ok(
        "Default team",
        format!("{} (id {})", team, team_id),
    ));

    let Some(source) = default_source else {
        checks.push(Check::warn(
            "Default source",
            "not set",
            "set one with `logchef config set source <id|name>` to drop -S",
        ));
        return;
    };

    let sources = match client.list_sources(team_id).await {
        Ok(sources) => sources,
        Err(err) => {
            checks.push(Check::fail(
                "Default source",
                format!("could not list sources: {}", err),
                "check the team is correct and you have access",
            ));
            return;
        }
    };
    let source_id = match parse_id(&source) {
        Some(id) => Ok(id),
        None => select_source_id(&sources, &source, output_version).map_err(|err| err.to_string()),
    };
    let matched = source_id.and_then(|id| {
        sources
            .iter()
            .find(|s| s.id == id)
            .ok_or_else(|| format!("'{}' not found in team {}", source, team_id))
    });
    match matched {
        Ok(s) => checks.push(Check::ok(
            "Default source",
            format!("{} (id {}, {})", source, s.id, s.source_type_label()),
        )),
        Err(detail) => checks.push(Check::fail(
            "Default source",
            detail,
            "pick one from `logchef sources -t <team>`, then `logchef config set source <id|name>`",
        )),
    }
}

fn parse_id(value: &str) -> Option<i64> {
    value.trim().parse::<i64>().ok()
}

/// Prints the report (text or JSON) and returns after setting the process exit
/// code: 1 if any check failed, 0 otherwise (warnings are OK).
fn finish(checks: Vec<Check>, json: bool) -> Result<()> {
    let any_fail = checks.iter().any(|c| c.status == Status::Fail);
    let any_warn = checks.iter().any(|c| c.status == Status::Warn);

    if json {
        println!(
            "{}",
            serde_json::to_string_pretty(&checks).context("Failed to serialize checks")?
        );
    } else {
        let color = std::io::stdout().is_terminal();
        let width = checks.iter().map(|c| c.check.len()).max().unwrap_or(0);
        for c in &checks {
            let glyph = if color {
                format!("{}{}\x1b[0m", c.status.color(), c.status.glyph())
            } else {
                c.status.glyph().to_string()
            };
            println!("{} {:<width$}  {}", glyph, c.check, c.detail, width = width);
            if let Some(hint) = &c.hint {
                println!("  {:<width$}  → {}", "", hint, width = width);
            }
        }

        println!();
        if any_fail {
            println!("Found problems. Fix the ✗ items above and re-run `logchef doctor`.");
        } else if any_warn {
            println!("All good, with some warnings.");
        } else {
            println!("All checks passed. You're ready to query.");
        }
    }

    if any_fail {
        std::process::exit(1);
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn token_override_ignores_expired_saved_expiry() {
        let expired = chrono::Utc::now() - chrono::Duration::days(1);
        assert_eq!(applicable_expiry(true, Some(expired)), None);
    }

    #[test]
    fn saved_token_keeps_its_expiry() {
        let expired = chrono::Utc::now() - chrono::Duration::days(1);
        assert_eq!(applicable_expiry(false, Some(expired)), Some(expired));
        assert_eq!(applicable_expiry(false, None), None);
    }
}
