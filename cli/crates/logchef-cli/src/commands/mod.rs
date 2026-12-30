pub mod admin;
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
mod documents;
pub mod explain;
pub mod fields;
pub mod find;
pub mod histogram;
pub mod history;
pub mod investigate;
pub mod open;
pub(crate) mod prompt;
pub mod provisioning;
pub mod query;
pub mod reports;
pub mod saved_queries;
pub mod schema;
mod secret_input;
pub mod shares;
pub mod silences;
pub mod skills;
pub mod sources;
pub mod sql;
pub mod tail;
pub mod teams;
pub mod views;
pub mod whoami;

use anyhow::{Context, Result};
use chrono::Duration;
use clap::Args;
use logchef_core::api::{Client, Source, Team};
use logchef_core::cache::{
    Cache, Identifier, IdentifierMode, parse_identifier, resolve_unique_name,
};
use std::collections::{BTreeMap, HashMap};
use std::io::{IsTerminal, Read, Write};

use crate::cli::OutputVersion;

/// Shared `--id` / `--name` disambiguation flags for commands that take a
/// positional object identifier (ID or name).
#[derive(Args, Clone, Copy, Debug, Default)]
pub(crate) struct IdentifierFlags {
    /// Force numeric ID parsing for the positional identifier
    #[arg(long, conflicts_with = "name")]
    pub(crate) id: bool,

    /// Force name lookup for the positional identifier (for numeric names like "404")
    #[arg(long, conflicts_with = "id")]
    pub(crate) name: bool,
}

impl IdentifierFlags {
    pub(crate) fn mode(self) -> IdentifierMode {
        if self.id {
            IdentifierMode::Id
        } else if self.name {
            IdentifierMode::Name
        } else {
            IdentifierMode::Auto
        }
    }
}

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

/// Caches source names and non-colliding target-ref aliases for a team.
/// A target-ref alias is cached only when no source shares that name and only
/// one source has that target ref.
pub(crate) fn cache_sources(cache: &mut Cache, team_id: i64, sources: &[Source]) {
    let mut name_counts: HashMap<String, usize> = HashMap::new();
    let mut target_counts: HashMap<String, usize> = HashMap::new();
    for source in sources {
        *name_counts
            .entry(source.name.to_ascii_lowercase())
            .or_insert(0) += 1;
        if let Some(target_ref) = source.target_ref() {
            *target_counts
                .entry(target_ref.to_ascii_lowercase())
                .or_insert(0) += 1;
        }
    }
    let mut cache_entries = Vec::with_capacity(sources.len() * 2);
    for source in sources {
        if name_counts
            .get(&source.name.to_ascii_lowercase())
            .copied()
            .unwrap_or(0)
            == 1
        {
            cache_entries.push((source.name.clone(), source.id));
        }
        if let Some(target_ref) = source.target_ref() {
            let lower = target_ref.to_ascii_lowercase();
            if !name_counts.contains_key(&lower)
                && target_counts.get(&lower).copied().unwrap_or(0) == 1
            {
                cache_entries.push((target_ref, source.id));
            }
        }
    }
    cache.set_sources(team_id, &cache_entries);
}

/// Selects the ID of the entry that `name` refers to, from the entries that
/// match it ignoring case. The exact spelling wins. When several match and none
/// is exact, v2 fails with exit 6 and candidate IDs, and v1 takes the first
/// and says so on stderr.
pub(crate) fn resolve_name<T>(
    resource: &str,
    name: &str,
    matches: &[&T],
    id_of: impl Fn(&T) -> i64,
    name_of: impl Fn(&T) -> String,
    output_version: OutputVersion,
) -> Result<i64> {
    match resolve_unique_name(resource, name, matches, id_of, name_of) {
        Err(logchef_core::Error::AmbiguousIdentifier { candidates, .. })
            if !output_version.is_v2() =>
        {
            let labels: Vec<String> = candidates
                .iter()
                .map(|c| format!("{} (ID {})", c.name, c.id))
                .collect();
            eprintln!(
                "warning: {resource} name '{name}' matches {} entries. Using {}, not {}. Pass the ID to choose.",
                labels.len(),
                labels[0],
                labels[1..].join(", ")
            );
            Ok(candidates[0].id)
        }
        result => Ok(result?),
    }
}

/// Selects a team ID by name from an already-fetched list.
pub(crate) fn select_team_id(
    teams: &[Team],
    name: &str,
    output_version: OutputVersion,
) -> Result<i64> {
    let matches: Vec<_> = teams
        .iter()
        .filter(|team| team.name.eq_ignore_ascii_case(name))
        .collect();
    resolve_name(
        "Team",
        name,
        &matches,
        |team| team.id,
        |team| team.name.clone(),
        output_version,
    )
}

/// Selects a source ID by name, or else by target ref, from an
/// already-fetched list.
pub(crate) fn select_source_id(
    sources: &[Source],
    name: &str,
    output_version: OutputVersion,
) -> Result<i64> {
    let mut matches: Vec<_> = sources
        .iter()
        .filter(|source| source.name.eq_ignore_ascii_case(name))
        .collect();
    if matches.is_empty() {
        matches = sources
            .iter()
            .filter(|source| {
                source
                    .target_ref()
                    .is_some_and(|target| target.eq_ignore_ascii_case(name))
            })
            .collect();
    }
    resolve_name(
        "Source",
        name,
        &matches,
        |source| source.id,
        |source| source.name.clone(),
        output_version,
    )
}

/// Resolves a team identifier (ID or name) to a team ID, populating the cache
/// on a name lookup. Shared by the non-interactive commands.
pub(crate) async fn resolve_team(
    client: &Client,
    cache: &mut Cache,
    team: Option<String>,
    output_version: OutputVersion,
) -> Result<i64> {
    let team = team.ok_or_else(|| {
        logchef_core::Error::invalid_input(
            "Team not specified. Use --team or set defaults.team. List teams with 'logchef teams'.",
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
            select_team_id(&teams, &name, output_version)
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
    output_version: OutputVersion,
) -> Result<i64> {
    let source = source.ok_or_else(|| {
        logchef_core::Error::invalid_input(
            "Source not specified. Use --source or set defaults.source. List sources with 'logchef sources --team <team>'.",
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
            cache_sources(cache, team_id, &sources);
            select_source_id(&sources, &name, output_version)
        }
    }
}

/// Resolves a source given by id without a team, or by name within the team.
pub(crate) async fn resolve_source_id(
    client: &Client,
    cache: &mut Cache,
    team: Option<String>,
    source: String,
    output_version: OutputVersion,
) -> Result<i64> {
    if let Identifier::Id(id) = parse_identifier(&source) {
        return Ok(id);
    }
    let team_id = resolve_team(client, cache, team, output_version).await?;
    resolve_source(client, cache, team_id, Some(source), output_version).await
}

/// Diffs `keys` between two JSON resource snapshots (`before` and `after`).
pub(crate) fn diff_json_fields(
    before: &serde_json::Value,
    after: &serde_json::Value,
    keys: &[&str],
) -> BTreeMap<String, (serde_json::Value, serde_json::Value)> {
    let mut changes = BTreeMap::new();
    for &key in keys {
        let old_val = before.get(key).cloned().unwrap_or(serde_json::Value::Null);
        let new_val = after.get(key).cloned().unwrap_or(serde_json::Value::Null);
        if !json_values_equal(&old_val, &new_val) {
            changes.insert(key.to_owned(), (old_val, new_val));
        }
    }
    changes
}

pub(crate) fn changes_to_json(
    changes: &BTreeMap<String, (serde_json::Value, serde_json::Value)>,
) -> serde_json::Value {
    let obj: serde_json::Map<String, serde_json::Value> = changes
        .iter()
        .map(|(k, (from, to))| (k.clone(), serde_json::json!({"from": from, "to": to})))
        .collect();
    serde_json::Value::Object(obj)
}

fn json_values_equal(a: &serde_json::Value, b: &serde_json::Value) -> bool {
    if a == b {
        return true;
    }
    match (a.as_f64(), b.as_f64()) {
        (Some(x), Some(y)) => x == y,
        _ => false,
    }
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
    let request: serde_json::Value = serde_json::from_str(&text).map_err(|e| {
        logchef_core::Error::invalid_input(format!(
            "The request in '{file}' is not valid JSON: {e}"
        ))
    })?;
    if !request.is_object() {
        return Err(logchef_core::Error::invalid_input(format!(
            "The request in '{file}' must be a JSON object, the body of {expected}"
        ))
        .into());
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
        DeleteConfirm::RefuseNonInteractive => Err(logchef_core::Error::invalid_input(format!(
            "Refusing to delete {subject} without --yes: stdin is not a terminal."
        ))
        .into()),
        DeleteConfirm::Prompt => {
            eprint!("{prompt}");
            let _ = std::io::stderr().flush();
            let mut answer = String::new();
            std::io::stdin()
                .read_line(&mut answer)
                .context("Failed to read confirmation")?;
            if !confirm_from_answer(&answer) {
                return Err(logchef_core::Error::invalid_input("Delete cancelled.").into());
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
