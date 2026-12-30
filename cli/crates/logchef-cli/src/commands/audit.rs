use anyhow::{Context, Result};
use chrono::{DateTime, Utc};
use clap::{Args, Subcommand};
use logchef_core::Config;
use logchef_core::api::{AuditEvent, AuditEventFilter};
use logchef_core::auth::API_TOKENS_PAGE;

use crate::cli::{GlobalArgs, OutputVersion};
use crate::commands::parse_lookback;
use crate::session;
use crate::ui;

#[derive(Args)]
#[command(after_help = format!("EXAMPLES:
  # Every source change in the last 24 hours
  logchef audit list --action source. --since 24h

  # One source's history as JSON lines
  logchef audit list --target source:7 --output jsonl

  # Failed sign-ins over the last week
  logchef audit list --action session.login --outcome failure --since 7d

The audit log is for global admins. Use an API token with the audit:read scope
(pass it with --token or LOGCHEF_AUTH_TOKEN). Create one under
{API_TOKENS_PAGE}. A `logchef auth`
sign-in cannot read it."))]
pub struct AuditArgs {
    #[command(subcommand)]
    command: AuditCommand,
}

#[derive(Subcommand)]
enum AuditCommand {
    /// List audit events, newest first.
    List(ListArgs),
    /// Stream matching audit events as NDJSON, one per line
    Export {
        #[command(flatten)]
        filters: Filters,
        /// Write to a new file instead of stdout
        #[arg(long)]
        out: Option<std::path::PathBuf>,
    },
}

#[derive(Args, Default)]
struct Filters {
    #[arg(long)]
    team_id: Option<i64>,
    #[arg(long)]
    source_id: Option<i64>,
    #[arg(long)]
    auth_method: Option<String>,
    #[arg(long)]
    credential_id: Option<String>,
    #[arg(long,value_parser=["asc","desc"])]
    order: Option<String>,
    /// Start of the range: a lookback such as 24h or 7d, or an RFC 3339
    /// time. Default: 7 days before --until.
    #[arg(long)]
    since: Option<String>,

    /// End of the range, in the same forms as --since. Default: now.
    #[arg(long)]
    until: Option<String>,

    /// An exact action such as source.update, or a resource with a trailing
    /// dot such as source.
    #[arg(long)]
    action: Option<String>,

    /// User ID of the actor.
    #[arg(long)]
    actor: Option<i64>,

    /// Target type, or type:id such as source:7.
    #[arg(long)]
    target: Option<String>,

    /// Outcome.
    #[arg(long)]
    outcome: Option<Outcome>,
}

#[derive(Args)]
struct ListArgs {
    #[command(flatten)]
    filters: Filters,
    /// Maximum number of events. The CLI pages through the results.
    #[arg(long, short = 'l', default_value_t = 100)]
    limit: usize,

    /// Resume listing from a previous page's `next_cursor`.
    #[arg(long)]
    cursor: Option<String>,

    /// Fetch every page until `next_cursor` is empty (ignores `--limit`).
    #[arg(long)]
    all: bool,

    /// Output format.
    #[arg(long, default_value = "table")]
    output: OutputFormat,
}

#[derive(Clone, Copy, Debug, clap::ValueEnum)]
enum Outcome {
    Success,
    Failure,
}

#[derive(Clone, Copy, Debug, clap::ValueEnum)]
enum OutputFormat {
    Table,
    Json,
    Jsonl,
}

pub async fn run(args: AuditArgs, global: GlobalArgs) -> Result<()> {
    match args.command {
        AuditCommand::List(args) => list(args, global).await,
        AuditCommand::Export { filters, out } => {
            use std::io::Write;
            let filter = build_filter(&filters, Utc::now())?;
            let s = session::authed(&Config::load()?, &global)?;
            let mut response = s
                .client
                .export_audit_events(&filter)
                .await
                .map_err(explain_forbidden)?;
            let mut writer: Box<dyn Write> = match out {
                Some(path) => Box::new(
                    std::fs::File::create_new(&path)
                        .with_context(|| format!("Cannot create {}", path.display()))?,
                ),
                None => Box::new(std::io::stdout().lock()),
            };
            while let Some(chunk) = response.chunk().await.map_err(logchef_core::Error::from)? {
                writer.write_all(&chunk)?;
            }
            writer.flush()?;
            Ok(())
        }
    }
}

async fn list(args: ListArgs, global: GlobalArgs) -> Result<()> {
    if !args.all && args.limit == 0 {
        return Err(logchef_core::Error::invalid_input("--limit must be at least 1").into());
    }
    let filter = build_filter(&args.filters, Utc::now())?;
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;

    let page = s
        .client
        .list_audit_events_paged(&filter, args.limit, args.cursor.as_deref(), args.all)
        .await
        .map_err(explain_forbidden)?;

    match args.output {
        OutputFormat::Json => match global.output_version {
            OutputVersion::V1 => println!("{}", serde_json::to_string_pretty(&page.items)?),
            OutputVersion::V2 => println!(
                "{}",
                serde_json::to_string_pretty(&ui::PagedList::new(
                    &page.items,
                    page.next_cursor.as_deref(),
                ))?
            ),
        },
        OutputFormat::Jsonl => {
            for event in &page.items {
                println!("{}", serde_json::to_string(event)?);
            }
        }
        OutputFormat::Table => print!("{}", render_table(&page.items)),
    }
    Ok(())
}

fn build_filter(args: &Filters, now: DateTime<Utc>) -> Result<AuditEventFilter> {
    let (target_type, target_id) = match args.target.as_deref() {
        None => (None, None),
        Some(target) => parse_target(target)?,
    };
    Ok(AuditEventFilter {
        team_id: args.team_id,
        source_id: args.source_id,
        auth_method: args.auth_method.clone(),
        credential_id: args.credential_id.clone(),
        order: args.order.clone(),
        from: args
            .since
            .as_deref()
            .map(|s| parse_time(s, now))
            .transpose()?,
        to: args
            .until
            .as_deref()
            .map(|s| parse_time(s, now))
            .transpose()?,
        action: args.action.clone(),
        actor_id: args.actor,
        target_type,
        target_id,
        outcome: args.outcome.map(|outcome| match outcome {
            Outcome::Success => "success".to_owned(),
            Outcome::Failure => "failure".to_owned(),
        }),
    })
}

/// Reads an RFC 3339 time, or a lookback such as 24h counted back from now.
fn parse_time(value: &str, now: DateTime<Utc>) -> Result<DateTime<Utc>> {
    if let Ok(time) = DateTime::parse_from_rfc3339(value) {
        return Ok(time.with_timezone(&Utc));
    }
    let lookback = parse_lookback(value).map_err(|_| {
        logchef_core::Error::invalid_input(format!(
            "'{value}' is neither a lookback such as 24h or 7d nor an RFC 3339 time"
        ))
    })?;
    Ok(now - lookback)
}

fn parse_target(value: &str) -> Result<(Option<String>, Option<String>)> {
    match value.split_once(':') {
        None if !value.is_empty() => Ok((Some(value.to_owned()), None)),
        Some((kind, id)) if !kind.is_empty() && !id.is_empty() => {
            Ok((Some(kind.to_owned()), Some(id.to_owned())))
        }
        _ => Err(logchef_core::Error::invalid_input(
            "--target takes a type such as source, or type:id such as source:7",
        )
        .into()),
    }
}

/// The server refuses the audit log with a 403 to anyone but a global admin,
/// to an API token without audit:read, and to every OAuth sign-in. The
/// generic 403 hint (team/source access, sign in again) would mislead, so the
/// error is replaced.
fn explain_forbidden(err: logchef_core::Error) -> anyhow::Error {
    let scope_denied = err.is_scope_denied();
    match err {
        logchef_core::Error::Api {
            status: Some(403),
            message,
            error_type,
            ..
        } => anyhow::Error::new(
            ui::PlainApiError::new(
                Some(403),
                format!(
                    "The server refused the audit log{}\n\
                     Reading it needs a global admin's API token with the audit:read scope (or *). \
                     A `logchef auth` sign-in cannot read it. Create one under {API_TOKENS_PAGE}, \
                     then pass it with --token or LOGCHEF_AUTH_TOKEN.",
                    // A missing scope's message says what the advice below says.
                    if scope_denied {
                        ".".to_owned()
                    } else {
                        format!(": {message}")
                    }
                ),
                error_type,
            )
            .preserve_v1_as_local(),
        ),
        other => anyhow::Error::new(other).context("Failed to list audit events"),
    }
}

fn render_table(events: &[AuditEvent]) -> String {
    if events.is_empty() {
        return "No audit events found.\n".to_owned();
    }
    let mut out = format!(
        "{:<24} {:<46} {:<28} {:<30} {:<8} IP\n{}\n",
        "TIME (UTC)",
        "ACTOR",
        "ACTION",
        "TARGET",
        "OUTCOME",
        "-".repeat(146)
    );
    for event in events {
        out.push_str(&format!(
            "{:<24} {:<46} {:<28} {:<30} {:<8} {}\n",
            event.occurred_at.format("%Y-%m-%d %H:%M:%S%.3f"),
            ui::truncate(&actor(event), 46),
            ui::truncate(&event.action, 28),
            ui::truncate(&target(event), 30),
            event.outcome,
            event.ip,
        ));
    }
    out.push_str(&format!("\n{} events\n", events.len()));
    out
}

fn oauth_client_display(event: &AuditEvent) -> Option<String> {
    if event.auth_method != "oauth_api" && event.auth_method != "oauth_mcp" {
        return None;
    }
    let from_detail = event
        .detail
        .get("client_name")
        .and_then(|v| v.as_str())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_owned);
    let mut client = from_detail.unwrap_or_else(|| match event.client_id.as_str() {
        "logchef-cli" => "Logchef CLI".to_owned(),
        "logchef-mcp" => "Local MCP client".to_owned(),
        other => other.to_owned(),
    });
    if client.is_empty() {
        return None;
    }
    if event.detail.get("client_kind").and_then(|v| v.as_str()) == Some("dynamic")
        && !client.contains("(unverified)")
    {
        client.push_str(" (unverified)");
    }
    Some(client)
}

/// The actor label, with "via <client> sign-in" for OAuth sign-ins and the
/// auth method for other non-session callers.
fn actor(event: &AuditEvent) -> String {
    let label = if event.actor_label.is_empty() {
        &event.actor_type
    } else {
        &event.actor_label
    };
    if let Some(client) = oauth_client_display(event) {
        format!("{label} via {client} sign-in")
    } else if event.auth_method == "session" {
        label.clone()
    } else {
        format!("{label} ({})", event.auth_method)
    }
}

fn target(event: &AuditEvent) -> String {
    let name = if event.target_label.is_empty() {
        &event.target_id
    } else {
        &event.target_label
    };
    format!("{}:{}", event.target_type, name)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn now() -> DateTime<Utc> {
        "2026-11-16T12:00:00Z".parse().expect("parse now")
    }

    fn args(since: Option<&str>, target: Option<&str>) -> Filters {
        Filters {
            since: since.map(str::to_owned),
            until: None,
            action: Some("source.".to_owned()),
            actor: Some(3),
            target: target.map(str::to_owned),
            outcome: Some(Outcome::Failure),
            ..Filters::default()
        }
    }

    #[test]
    fn since_takes_a_lookback_or_an_rfc3339_time() {
        let lookback = build_filter(&args(Some("24h"), None), now()).expect("lookback");
        assert_eq!(
            lookback.from,
            Some("2026-11-15T12:00:00Z".parse().expect("parse"))
        );
        let absolute =
            build_filter(&args(Some("2026-11-10T09:00:00+05:30"), None), now()).expect("rfc3339");
        assert_eq!(
            absolute.from,
            Some("2026-11-10T03:30:00Z".parse().expect("parse"))
        );
        assert!(build_filter(&args(Some("yesterday"), None), now()).is_err());
    }

    #[test]
    fn target_takes_a_type_or_type_and_id() {
        let filter = build_filter(&args(None, Some("source:7")), now()).expect("type:id");
        assert_eq!(filter.target_type.as_deref(), Some("source"));
        assert_eq!(filter.target_id.as_deref(), Some("7"));
        assert_eq!(filter.outcome.as_deref(), Some("failure"));
        assert_eq!(filter.actor_id, Some(3));
        assert_eq!(filter.from, None);

        let kind = build_filter(&args(None, Some("team")), now()).expect("type");
        assert_eq!(kind.target_type.as_deref(), Some("team"));
        assert_eq!(kind.target_id, None);

        for bad in [":7", "source:", ""] {
            assert!(
                build_filter(&args(None, Some(bad)), now()).is_err(),
                "{bad}"
            );
        }
    }

    #[test]
    fn a_403_names_the_audit_read_token() {
        let err = explain_forbidden(logchef_core::Error::api(Some(403), "Admin access required"));
        let text = format!("{err:#}");
        assert!(text.contains("audit:read"), "{text}");
        assert!(text.contains("Admin access required"), "{text}");
        assert_eq!(
            text.matches(
                "Create one under your user menu > Profile > API tokens (/settings/profile)"
            )
            .count(),
            1,
            "{text}"
        );
        assert_eq!(crate::ui::hint_for_error(&err), None);
    }

    #[test]
    fn renders_oauth_actor_as_via_client_sign_in() {
        let mut detail = serde_json::Map::new();
        detail.insert("client_name".into(), serde_json::json!("Logchef CLI"));
        let cli_event = AuditEvent {
            id: "1".into(),
            occurred_at: now(),
            action: "alert.create".into(),
            outcome: "success".into(),
            reason: String::new(),
            actor_type: "user".into(),
            actor_id: Some(1),
            actor_label: "alice@example.com".into(),
            auth_method: "oauth_api".into(),
            credential_id: "9".into(),
            client_id: "logchef-cli".into(),
            target_type: "alert".into(),
            target_id: "4".into(),
            target_label: "High 5xx".into(),
            team_id: None,
            source_id: Some(2),
            ip: "127.0.0.1".into(),
            user_agent: "logchef-cli/test".into(),
            http_method: "POST".into(),
            route: "/api/v1/alerts/".into(),
            status: 201,
            changes: serde_json::Map::new(),
            detail,
        };
        assert_eq!(
            actor(&cli_event),
            "alice@example.com via Logchef CLI sign-in"
        );
        let table = render_table(&[cli_event]);
        assert!(
            table.contains("alice@example.com via Logchef CLI sign-in"),
            "{table}"
        );

        let mut dcr_detail = serde_json::Map::new();
        dcr_detail.insert("client_name".into(), serde_json::json!("Acme Agent"));
        dcr_detail.insert("client_kind".into(), serde_json::json!("dynamic"));
        let dcr_event = AuditEvent {
            id: "2".into(),
            occurred_at: now(),
            action: "query.run".into(),
            outcome: "success".into(),
            reason: String::new(),
            actor_type: "user".into(),
            actor_id: Some(1),
            actor_label: "alice@example.com".into(),
            auth_method: "oauth_mcp".into(),
            credential_id: "10".into(),
            client_id: "dcr-acme".into(),
            target_type: "source".into(),
            target_id: "2".into(),
            target_label: "app".into(),
            team_id: Some(1),
            source_id: Some(2),
            ip: "127.0.0.1".into(),
            user_agent: "acme/1.0".into(),
            http_method: "POST".into(),
            route: "/mcp".into(),
            status: 200,
            changes: serde_json::Map::new(),
            detail: dcr_detail,
        };
        assert_eq!(
            actor(&dcr_event),
            "alice@example.com via Acme Agent (unverified) sign-in"
        );
    }
}
