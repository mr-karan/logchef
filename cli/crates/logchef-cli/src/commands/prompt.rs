//! The interactive pickers for a team, a source or any other list.

use anyhow::{Context, Result};
use inquire::Select;
use logchef_core::api::Client;
use logchef_core::cache::Cache;

use crate::commands::cache_sources;

/// Asks the user to pick one of `items`, shown as `label` renders them.
pub(crate) fn pick<'a, T>(
    kind: &str,
    items: &'a [T],
    label: impl Fn(&T) -> String,
) -> Result<&'a T> {
    let options: Vec<String> = items.iter().map(label).collect();
    let choice = Select::new(&format!("Select {kind}:"), options)
        .raw_prompt()
        .with_context(|| format!("Failed to select {kind}"))?;
    Ok(&items[choice.index])
}

pub(crate) async fn prompt_team(client: &Client, cache: &mut Cache) -> Result<i64> {
    let teams = client.list_teams().await.context("Failed to list teams")?;
    if teams.is_empty() {
        anyhow::bail!("No teams available");
    }
    let team = pick("team", &teams, |t| format!("{} (ID: {})", t.name, t.id))?;
    cache.set_teams(
        &teams
            .iter()
            .map(|t| (t.name.clone(), t.id))
            .collect::<Vec<_>>(),
    );
    Ok(team.id)
}

pub(crate) async fn prompt_source(client: &Client, team_id: i64, cache: &mut Cache) -> Result<i64> {
    let sources = client
        .list_sources(team_id)
        .await
        .context("Failed to list sources")?;
    if sources.is_empty() {
        anyhow::bail!("No sources available for this team");
    }
    let source = pick("source", &sources, |s| s.display_name())?;
    cache_sources(cache, team_id, &sources);
    Ok(source.id)
}
