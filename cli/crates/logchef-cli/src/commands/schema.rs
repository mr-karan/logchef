use anyhow::{Context, Result};
use clap::Args;
use logchef_core::Config;
use logchef_core::api::Column;
use logchef_core::cache::Cache;

use crate::cli::GlobalArgs;
use crate::commands::prompt::{prompt_source, prompt_team};
use crate::commands::{resolve_source, resolve_team};
use crate::session;
use crate::ui;

#[derive(Args)]
pub struct SchemaArgs {
    /// Team ID or name
    #[arg(long, short = 't')]
    team: Option<String>,

    /// Source ID or name
    #[arg(long, short = 'S')]
    source: Option<String>,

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

pub async fn run(args: SchemaArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let (client, ctx) = (&s.client, &s.ctx);

    let mut cache = Cache::new(&ctx.server_url);
    let default_team = ctx.defaults.team_with_env();
    let default_source = ctx.defaults.source_with_env();

    let is_interactive = args.team.is_none()
        && args.source.is_none()
        && default_team.is_none()
        && default_source.is_none()
        && crate::ui::interactive();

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

    let source_id = if is_interactive {
        prompt_source(client, team_id, &mut cache).await?
    } else {
        resolve_source(
            client,
            &mut cache,
            team_id,
            args.source.or(default_source),
            global.output_version,
        )
        .await?
    };

    let columns = client
        .get_schema(team_id, source_id)
        .await
        .context("Failed to get schema")?;

    if columns.is_empty() {
        ui::print_empty_list(
            global.output_version,
            matches!(args.output, OutputFormat::Json),
            matches!(args.output, OutputFormat::Jsonl),
            "No columns found for this source.",
        );
        return Ok(());
    }

    match args.output {
        OutputFormat::Json => {
            println!("{}", serde_json::to_string_pretty(&columns)?);
        }
        OutputFormat::Jsonl => {
            for col in columns {
                println!("{}", serde_json::to_string(&col)?);
            }
        }
        OutputFormat::Text | OutputFormat::Table => {
            print_schema_table(&columns);
            println!("\n{} columns", columns.len());
        }
    }

    Ok(())
}

fn print_schema_table(columns: &[Column]) {
    let has_descriptions = columns.iter().any(|col| col.description.is_some());
    if has_descriptions {
        println!("{:<30} {:<30} DESCRIPTION", "NAME", "TYPE");
        println!("{}", "-".repeat(90));
    } else {
        println!("{:<30} TYPE", "NAME");
        println!("{}", "-".repeat(60));
    }

    for col in columns {
        if has_descriptions {
            println!(
                "{:<30} {:<30} {}",
                col.name,
                col.column_type,
                col.description.as_deref().unwrap_or("")
            );
        } else {
            println!("{:<30} {}", col.name, col.column_type);
        }
    }
}
