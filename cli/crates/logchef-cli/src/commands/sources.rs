use super::documents::Target;
use anyhow::{Context, Result};
use clap::{Args, Subcommand};
use logchef_core::Config;
use logchef_core::api::SourceDetail;
use logchef_core::cache::Cache;
use serde::Serialize;

use crate::cli::GlobalArgs;
use crate::commands::prompt::prompt_team;
use crate::commands::resolve_team;
use crate::session;
use crate::ui;

#[derive(Args)]
pub struct SourcesArgs {
    #[command(subcommand)]
    command: Option<Command>,
    /// Team ID or name
    #[arg(long, short = 't', global = true)]
    team: Option<String>,

    /// Output format
    #[arg(long, global = true, default_value = "text")]
    output: OutputFormat,
}

#[derive(Subcommand)]
enum Command {
    /// Show the full source configuration
    Show(Target),
    /// Inspect storage and schema statistics
    Stats(Inspect),
    /// Inspect recent source activity
    Activity(Inspect),
    /// List stream fields
    StreamFields(Target),
}

#[derive(Args)]
struct Inspect {
    #[command(flatten)]
    target: Target,
    /// Bypass the inspection cache
    #[arg(long)]
    refresh: bool,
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
        prompt_team(client, &mut cache).await?
    } else {
        resolve_team(
            client,
            &mut cache,
            args.team.or(default_team),
            global.output_version,
        )
        .await?
    };

    if let Some(command) = args.command {
        let (target, detail) = match command {
            Command::Show(t) => (t, SourceDetail::Show),
            Command::Stats(i) => (i.target, SourceDetail::Stats(i.refresh)),
            Command::Activity(i) => (i.target, SourceDetail::Activity(i.refresh)),
            Command::StreamFields(t) => (t, SourceDetail::StreamFields),
        };
        let id = target
            .resolve("source", client.list_sources(team_id), |s| (s.id, &s.name))
            .await?;
        let data = client.source_detail(team_id, id, detail).await?;
        if matches!(args.output, OutputFormat::Jsonl) {
            println!("{}", data.raw);
        } else {
            println!("{:#}", data.raw);
        }
        return Ok(());
    }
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
                let desc_truncated = ui::truncate(desc, 32);
                let target = row.target.as_deref().unwrap_or("-");
                let connected = if row.connected { "yes" } else { "no" };

                println!(
                    "{:<4} {:<24} {:<16} {:<32} {:<10} {}",
                    row.id,
                    ui::truncate(&row.name, 24),
                    ui::truncate(&row.source_type, 16),
                    ui::truncate(target, 32),
                    connected,
                    desc_truncated
                );
            }
            println!("\n{} sources", rows.len());
        }
    }

    Ok(())
}
