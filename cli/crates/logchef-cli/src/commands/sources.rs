use anyhow::{Context, Result};
use clap::Args;
use inquire::Select;
use logchef_core::Config;
use logchef_core::api::Client;
use logchef_core::cache::Cache;
use serde::Serialize;

use crate::cli::GlobalArgs;
use crate::commands::resolve_team;
use crate::session;
use crate::ui;

#[derive(Args)]
pub struct SourcesArgs {
    /// Team ID or name
    #[arg(long, short = 't')]
    team: Option<String>,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Clone, Debug, clap::ValueEnum)]
enum OutputFormat {
    Text,
    Json,
    Jsonl,
    Table,
}

#[derive(Serialize)]
struct SourceOut {
    id: i64,
    name: String,
    source_type: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    target: Option<String>,
    connected: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    description: Option<String>,
}

pub async fn run(args: SourcesArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let (client, ctx) = (&s.client, &s.ctx);

    let mut cache = Cache::new(&ctx.server_url);
    let default_team = ctx.defaults.team_with_env();

    let is_interactive = args.team.is_none() && default_team.is_none() && crate::ui::interactive();

    let team_id = if is_interactive {
        prompt_team_interactive(client, &mut cache).await?
    } else {
        resolve_team(
            client,
            &mut cache,
            args.team.or(default_team),
            global.output_version,
        )
        .await?
    };

    let sources = client
        .list_sources(team_id)
        .await
        .context("Failed to list sources")?;

    if sources.is_empty() {
        ui::print_empty_list(
            global.output_version,
            matches!(args.output, OutputFormat::Json),
            matches!(args.output, OutputFormat::Jsonl),
            "No sources available for this team.",
        );
        return Ok(());
    }

    let rows: Vec<SourceOut> = sources
        .into_iter()
        .map(|s| {
            let source_type = s.source_type_label().to_string();
            let target = s.target_ref();
            SourceOut {
                id: s.id,
                name: s.name,
                source_type,
                target,
                connected: s.is_connected,
                description: s.description,
            }
        })
        .collect();

    match args.output {
        OutputFormat::Json => {
            println!("{}", serde_json::to_string_pretty(&rows)?);
        }
        OutputFormat::Jsonl => {
            for row in rows {
                println!("{}", serde_json::to_string(&row)?);
            }
        }
        OutputFormat::Text | OutputFormat::Table => {
            println!(
                "{:<4} {:<24} {:<16} {:<32} {:<10} DESCRIPTION",
                "ID", "NAME", "TYPE", "TARGET", "CONNECTED"
            );
            println!("{}", "-".repeat(112));
            for row in &rows {
                let desc = row.description.as_deref().unwrap_or("");
                let desc_truncated = truncate_str(desc, 32);
                let target = row.target.as_deref().unwrap_or("-");
                let connected = if row.connected { "yes" } else { "no" };

                println!(
                    "{:<4} {:<24} {:<16} {:<32} {:<10} {}",
                    row.id,
                    truncate_str(&row.name, 24),
                    truncate_str(&row.source_type, 16),
                    truncate_str(target, 32),
                    connected,
                    desc_truncated
                );
            }
            println!("\n{} sources", rows.len());
        }
    }

    Ok(())
}

async fn prompt_team_interactive(client: &Client, cache: &mut Cache) -> Result<i64> {
    let teams = client.list_teams().await.context("Failed to list teams")?;
    if teams.is_empty() {
        anyhow::bail!("No teams available");
    }

    let options: Vec<String> = teams
        .iter()
        .map(|t| format!("{} (ID: {})", t.name, t.id))
        .collect();
    let selection = Select::new("Select team:", options)
        .prompt()
        .context("Failed to select team")?;

    let team = teams
        .iter()
        .find(|t| selection.starts_with(&t.name))
        .ok_or_else(|| anyhow::anyhow!("Team not found"))?;
    cache.set_teams(
        &teams
            .iter()
            .map(|t| (t.name.clone(), t.id))
            .collect::<Vec<_>>(),
    );
    Ok(team.id)
}

fn truncate_str(s: &str, max_len: usize) -> String {
    if s.len() > max_len {
        format!("{}...", &s[..max_len.saturating_sub(3)])
    } else {
        s.to_string()
    }
}
