pub mod advisor;
pub mod agent;
pub mod alerts;
pub mod audit;
pub mod auth;
pub mod collections;
pub mod completions;
pub mod config;
pub mod dashboards;
pub mod destinations;
pub mod doctor;
pub mod explain;
pub mod fields;
pub mod find;
pub mod histogram;
pub mod history;
pub mod open;
pub mod query;
pub mod reports;
pub mod saved_queries;
pub mod schema;
pub mod silences;
pub mod skills;
pub mod sources;
pub mod sql;
pub mod tail;
pub mod teams;
pub mod views;
pub mod whoami;

use anyhow::{Context, Result, bail};
use chrono::Duration;
use logchef_core::api::Client;
use logchef_core::cache::{Cache, Identifier, parse_identifier};
use std::io::{IsTerminal, Read, Write};

/// Parses a relative lookback string (e.g. `15m`, `1h`, `24h`, `7d`, `2w`)
/// into a `chrono::Duration`. A bare number is treated as minutes. Shared by
/// the commands that build a `now - lookback` window.
pub(crate) fn parse_lookback(s: &str) -> Result<Duration> {
    let s = s.trim();
    if s.is_empty() {
        return Ok(Duration::minutes(15));
    }

    let (num, unit) = if let Some(rest) = s.strip_suffix('m') {
        (rest, "m")
    } else if let Some(rest) = s.strip_suffix('h') {
        (rest, "h")
    } else if let Some(rest) = s.strip_suffix('d') {
        (rest, "d")
    } else if let Some(rest) = s.strip_suffix('w') {
        (rest, "w")
    } else {
        (s, "m")
    };

    let num: i64 = num.parse().context("Invalid duration number")?;

    match unit {
        "h" => Ok(Duration::hours(num)),
        "d" => Ok(Duration::days(num)),
        "w" => Ok(Duration::weeks(num)),
        _ => Ok(Duration::minutes(num)),
    }
}

/// Resolves a team identifier (ID or name) to a team ID, populating the cache
/// on a name lookup. Shared by the non-interactive commands.
pub(crate) async fn resolve_team(
    client: &Client,
    cache: &mut Cache,
    team: Option<String>,
) -> Result<i64> {
    let team = team.ok_or_else(|| {
        anyhow::anyhow!(
            "Team not specified. Use --team or set defaults.team. List teams with 'logchef teams'."
        )
    })?;

    match parse_identifier(&team) {
        Identifier::Id(id) => Ok(id),
        Identifier::Name(name) => {
            if let Some(id) = cache.get_team_id(&name) {
                return Ok(id);
            }
            let teams = client.list_teams().await.context("Failed to list teams")?;
            cache.set_teams(
                &teams
                    .iter()
                    .map(|team| (team.name.clone(), team.id))
                    .collect::<Vec<_>>(),
            );
            teams
                .iter()
                .find(|team| team.name.eq_ignore_ascii_case(&name))
                .map(|team| team.id)
                .ok_or_else(|| anyhow::anyhow!("Team '{}' not found", name))
        }
    }
}

/// Resolves a source identifier (ID, name, or target ref) to a source ID
/// within a team, populating the cache on a name lookup. Shared by the
/// non-interactive commands.
pub(crate) async fn resolve_source(
    client: &Client,
    cache: &mut Cache,
    team_id: i64,
    source: Option<String>,
) -> Result<i64> {
    let source = source.ok_or_else(|| {
        anyhow::anyhow!(
            "Source not specified. Use --source or set defaults.source. List sources with 'logchef sources --team <team>'."
        )
    })?;

    match parse_identifier(&source) {
        Identifier::Id(id) => Ok(id),
        Identifier::Name(name) => {
            if let Some(id) = cache.get_source_id(team_id, &name) {
                return Ok(id);
            }
            let sources = client
                .list_sources(team_id)
                .await
                .context("Failed to list sources")?;
            let mut cache_entries = sources
                .iter()
                .map(|source| (source.name.clone(), source.id))
                .collect::<Vec<_>>();
            for source in &sources {
                if let Some(target_ref) = source.target_ref() {
                    cache_entries.push((target_ref, source.id));
                }
            }
            cache.set_sources(team_id, &cache_entries);
            sources
                .iter()
                .find(|source| source.name.eq_ignore_ascii_case(&name))
                .or_else(|| {
                    sources.iter().find(|source| {
                        source
                            .target_ref()
                            .map(|target| target.eq_ignore_ascii_case(&name))
                            .unwrap_or(false)
                    })
                })
                .map(|source| source.id)
                .ok_or_else(|| anyhow::anyhow!("Source '{}' not found", name))
        }
    }
}

/// Resolves a source given by id without a team, or by name within the team.
pub(crate) async fn resolve_source_id(
    client: &Client,
    cache: &mut Cache,
    team: Option<String>,
    source: String,
) -> Result<i64> {
    if let Identifier::Id(id) = parse_identifier(&source) {
        return Ok(id);
    }
    let team_id = resolve_team(client, cache, team).await?;
    resolve_source(client, cache, team_id, Some(source)).await
}

pub(crate) fn read_json_object(file: &str, expected: &str) -> Result<serde_json::Value> {
    let text = if file == "-" {
        let mut text = String::new();
        std::io::stdin()
            .read_to_string(&mut text)
            .context("Failed to read the request from stdin")?;
        text
    } else {
        std::fs::read_to_string(file)
            .with_context(|| format!("Failed to read the request file '{file}'"))?
    };
    let request: serde_json::Value = serde_json::from_str(&text)
        .with_context(|| format!("The request in '{file}' is not valid JSON"))?;
    if !request.is_object() {
        bail!("The request in '{file}' must be a JSON object, the body of {expected}");
    }
    Ok(request)
}

#[derive(Debug, PartialEq, Eq)]
pub(crate) enum DeleteConfirm {
    Proceed,
    Prompt,
    RefuseNonInteractive,
}

pub(crate) fn delete_confirm_decision(
    yes: bool,
    stdin_is_terminal: bool,
    ci: bool,
) -> DeleteConfirm {
    if yes {
        DeleteConfirm::Proceed
    } else if stdin_is_terminal && !ci {
        DeleteConfirm::Prompt
    } else {
        DeleteConfirm::RefuseNonInteractive
    }
}

pub(crate) fn confirm_from_answer(answer: &str) -> bool {
    matches!(answer.trim().to_ascii_lowercase().as_str(), "y" | "yes")
}

pub(crate) fn sanitize_for_prompt(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    for ch in value.chars() {
        if ch.is_control() {
            out.extend(ch.escape_default());
        } else {
            out.push(ch);
        }
    }
    out
}

pub(crate) fn confirm_delete(yes: bool, subject: &str, prompt: &str) -> Result<()> {
    match delete_confirm_decision(yes, std::io::stdin().is_terminal(), crate::env_flags::ci()) {
        DeleteConfirm::Proceed => Ok(()),
        DeleteConfirm::RefuseNonInteractive => {
            bail!("Refusing to delete {subject} without --yes: stdin is not a terminal.");
        }
        DeleteConfirm::Prompt => {
            eprint!("{prompt}");
            let _ = std::io::stderr().flush();
            let mut answer = String::new();
            std::io::stdin()
                .read_line(&mut answer)
                .context("Failed to read confirmation")?;
            if !confirm_from_answer(&answer) {
                bail!("Delete cancelled.");
            }
            Ok(())
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sanitize_for_prompt_escapes_control_chars_and_keeps_printable_text() {
        assert_eq!(sanitize_for_prompt("5xx burst — prod"), "5xx burst — prod");
        let nasty = "safe\x1b[2K\rDelete rule 99?\n\x07\u{9b}31m";
        let sanitized = sanitize_for_prompt(nasty);
        assert!(!sanitized.chars().any(char::is_control), "{sanitized:?}");
        assert!(sanitized.contains("\\u{1b}"), "{sanitized}");
        assert!(sanitized.contains("\\r"), "{sanitized}");
        assert!(sanitized.contains("\\n"), "{sanitized}");
        assert!(sanitized.contains("\\u{7}"), "{sanitized}");
        assert!(sanitized.contains("\\u{9b}"), "{sanitized}");
    }
}
