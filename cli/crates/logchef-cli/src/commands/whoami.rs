use anyhow::{Context, Result};
use chrono::{DateTime, Utc};
use clap::Args;
use logchef_core::Config;
use logchef_core::api::{MeAuth, Team, User};
use logchef_core::auth;
use serde::Serialize;

use crate::cli::GlobalArgs;
use crate::session;

#[derive(Args)]
#[command(after_help = "EXAMPLES:
  # Show your identity, role, write grants, and teams
  logchef whoami

  # One-line JSON record (user + auth + teams) for scripting
  logchef whoami --output jsonl | jq '.teams[].name'")]
pub struct WhoamiArgs {
    /// Output format.
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Clone, Debug, clap::ValueEnum)]
enum OutputFormat {
    Text,
    Json,
    Jsonl,
}

#[derive(Serialize)]
struct WhoamiOutput {
    user: UserOutput,
    #[serde(skip_serializing_if = "Option::is_none")]
    auth: Option<AuthOutput>,
    teams: Vec<TeamOutput>,
}

#[derive(Serialize)]
struct AuthOutput {
    method: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    client_id: Option<String>,
    write_scopes: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    write_expires_at: Option<DateTime<Utc>>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    expired_write_scopes: Vec<String>,
}

#[derive(Serialize)]
struct UserOutput {
    id: i64,
    email: String,
    full_name: Option<String>,
    role: String,
    status: Option<String>,
}

#[derive(Serialize)]
struct TeamOutput {
    id: i64,
    name: String,
    role: Option<String>,
}

pub async fn run(args: WhoamiArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;

    let me = s.client.get_me().await.context("Failed to get user")?;
    let teams = s
        .client
        .list_teams()
        .await
        .context("Failed to list teams")?;
    let output = build_output(me.user, me.auth, teams);

    match args.output {
        OutputFormat::Json => println!("{}", serde_json::to_string_pretty(&output)?),
        OutputFormat::Jsonl => println!("{}", serde_json::to_string(&output)?),
        OutputFormat::Text => {
            println!(
                "{}{}",
                output.user.email,
                output
                    .user
                    .full_name
                    .as_ref()
                    .map(|name| format!(" ({})", name))
                    .unwrap_or_default()
            );
            println!("role: {}", output.user.role);
            if let Some(auth) = &output.auth
                && auth.method == "oauth"
            {
                println!("writes: {}", format_oauth_writes(auth));
            }
            println!("teams:");
            for team in output.teams {
                println!(
                    "  {}  {}{}",
                    team.id,
                    team.name,
                    team.role
                        .map(|role| format!(" ({})", role))
                        .unwrap_or_default()
                );
            }
        }
    }

    Ok(())
}

fn format_oauth_writes(auth: &AuthOutput) -> String {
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
        format!("{}{}", auth.write_scopes.join(", "), exp)
    } else if !auth.expired_write_scopes.is_empty() {
        let areas: Vec<&str> = auth
            .expired_write_scopes
            .iter()
            .map(|s| auth::write_area_for_scope(s).unwrap_or(s.as_str()))
            .collect();
        format!(
            "expired ({}) — run `logchef auth --allow-writes {}`",
            auth.expired_write_scopes.join(", "),
            areas.join(",")
        )
    } else {
        "none (read-only)".to_string()
    }
}

fn build_output(user: User, auth: Option<MeAuth>, teams: Vec<Team>) -> WhoamiOutput {
    WhoamiOutput {
        user: UserOutput {
            id: user.id,
            email: user.email,
            full_name: user.full_name,
            role: user.role,
            status: user.status,
        },
        auth: auth.map(|a| AuthOutput {
            method: a.method,
            client_id: a.client_id,
            write_scopes: a.write_scopes,
            write_expires_at: a.write_expires_at,
            expired_write_scopes: a.expired_write_scopes,
        }),
        teams: teams
            .into_iter()
            .map(|team| TeamOutput {
                id: team.id,
                name: team.name,
                role: team.role,
            })
            .collect(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn formats_active_expired_and_readonly_oauth_writes() {
        let exp: DateTime<Utc> = "2026-12-12T10:00:00Z".parse().unwrap();
        let active = AuthOutput {
            method: "oauth".into(),
            client_id: Some("logchef-cli".into()),
            write_scopes: vec!["alerts:write".into()],
            write_expires_at: Some(exp),
            expired_write_scopes: vec![],
        };
        assert_eq!(
            format_oauth_writes(&active),
            "alerts:write (expires 2026-12-12T10:00:00Z)"
        );

        let expired = AuthOutput {
            method: "oauth".into(),
            client_id: Some("logchef-cli".into()),
            write_scopes: vec![],
            write_expires_at: None,
            expired_write_scopes: vec!["alerts:write".into()],
        };
        assert_eq!(
            format_oauth_writes(&expired),
            "expired (alerts:write) — run `logchef auth --allow-writes alerts`"
        );

        let readonly = AuthOutput {
            method: "oauth".into(),
            client_id: Some("logchef-cli".into()),
            write_scopes: vec![],
            write_expires_at: None,
            expired_write_scopes: vec![],
        };
        assert_eq!(format_oauth_writes(&readonly), "none (read-only)");
    }
}
