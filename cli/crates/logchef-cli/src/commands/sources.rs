use super::{
    documents::{DeleteArgs, Output, Target, document_session},
    secret_input::{SecretInput, insert_secret},
};
use crate::ui::WriteAction;
use anyhow::{Context, Result};
use clap::{Args, Subcommand};
use logchef_core::Config;
use logchef_core::api::SourceDetail;
use logchef_core::cache::Cache;
use logchef_core::{Error, api::Client};
use serde::Serialize;
use serde_json::Value;

use crate::cli::GlobalArgs;
use crate::commands::prompt::prompt_team;
use crate::commands::resolve_team;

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
    /// List the team's sources, or all sources as a global admin
    List {
        #[arg(long, conflicts_with = "team")]
        all: bool,
    },
    /// Create a source from a JSON definition
    Create(SecretInput),
    /// Validate a connection without saving it
    Validate(SecretInput),
    /// Update source fields from JSON. Omit connection to keep it.
    Update {
        #[command(flatten)]
        target: Target,
        #[command(flatten)]
        input: SecretInput,
    },
    /// Delete the source
    Delete {
        #[command(flatten)]
        target: Target,
        #[command(flatten)]
        delete: DeleteArgs,
    },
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
    /// Inspect as a global admin without a team
    #[arg(long, conflicts_with = "team")]
    admin: bool,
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
    let scope = matches!(
        args.command,
        Some(
            Command::Create(_)
                | Command::Validate(_)
                | Command::Update { .. }
                | Command::Delete { .. }
        )
    )
    .then_some("sources:write");
    let s = document_session(&config, &global, scope)?;
    let (client, ctx) = (&s.client, &s.ctx);

    let version = global.output_version;
    let output = match args.output {
        OutputFormat::Json | OutputFormat::Jsonl => Output::Json,
        _ => Output::Text,
    };
    let inspect = match args.command {
        Some(Command::List { all: true }) => {
            let data = client.admin_sources().await?;
            return display(data.raw, args.output);
        }
        Some(Command::Create(input)) => {
            let body = definition(input, CREATE)?;
            return output.mutation(
                version,
                WriteAction::Created,
                client.create_source(&body).await?,
                None,
                &[],
            );
        }
        Some(Command::Validate(input)) => {
            let body = definition(
                input,
                &[
                    "source_type",
                    "connection",
                    "timestamp_field",
                    "severity_field",
                ],
            )?;
            return output.value(client.validate_source(&body).await?);
        }
        Some(Command::Update { target, input }) => {
            let body = definition(input, UPDATE)?;
            let id = admin_id(client, &target).await?;
            let before = output
                .before_item(version, client.admin_sources(), id)
                .await?;
            return output.mutation(
                version,
                WriteAction::Updated,
                client.update_source(id, &body).await?,
                before,
                UPDATE,
            );
        }
        Some(Command::Delete { target, delete }) => {
            let id = admin_id(client, &target).await?;
            return delete
                .run(
                    &format!("source {id}"),
                    client.delete_source(id),
                    output,
                    version,
                )
                .await;
        }
        Some(Command::Show(t)) => Some((t, false, SourceDetail::Show)),
        Some(Command::Stats(i)) => Some((i.target, i.admin, SourceDetail::Stats(i.refresh))),
        Some(Command::Activity(i)) => Some((i.target, i.admin, SourceDetail::Activity(i.refresh))),
        Some(Command::StreamFields(t)) => Some((t, false, SourceDetail::StreamFields)),
        None | Some(Command::List { all: false }) => None,
    };
    if let Some((target, admin, detail)) = inspect {
        let (team, id) = if admin {
            (None, admin_id(client, &target).await?)
        } else {
            let team = team_id(client, ctx, args.team, version).await?;
            (
                Some(team),
                target
                    .resolve("source", client.list_sources(team), |s| (s.id, &s.name))
                    .await?,
            )
        };
        return display(
            client.source_detail(team, id, detail).await?.raw,
            args.output,
        );
    }
    let team_id = team_id(client, ctx, args.team, version).await?;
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

async fn team_id(
    client: &Client,
    ctx: &logchef_core::config::Context,
    team: Option<String>,
    version: crate::cli::OutputVersion,
) -> Result<i64> {
    let mut cache = Cache::new(&ctx.server_url);
    let default_team = ctx.defaults.team_with_env();

    let is_interactive = team.is_none() && default_team.is_none() && crate::ui::interactive();

    if is_interactive {
        prompt_team(client, &mut cache).await
    } else {
        resolve_team(client, &mut cache, team.or(default_team), version).await
    }
}

async fn admin_id(client: &Client, target: &Target) -> Result<i64> {
    target
        .resolve("source", client.list_all_sources(), |s| (s.id, &s.name))
        .await
}

fn display(data: Value, output: OutputFormat) -> Result<()> {
    if matches!(output, OutputFormat::Jsonl) {
        match data {
            Value::Array(items) => {
                for item in items {
                    println!("{item}");
                }
            }
            _ => println!("{data}"),
        }
    } else {
        println!("{data:#}");
    }
    Ok(())
}

const CREATE: &[&str] = &[
    "name",
    "description",
    "source_type",
    "connection",
    "meta_is_auto_created",
    "meta_ts_field",
    "meta_severity_field",
    "ttl_days",
    "schema",
];
const UPDATE: &[&str] = &[
    "name",
    "description",
    "connection",
    "meta_ts_field",
    "meta_severity_field",
    "ttl_days",
];

fn definition(input: SecretInput, keys: &[&str]) -> Result<Value> {
    let (mut body, secret) = input.read("source", keys)?;
    if let Some(conn) = body.get("connection")
        && !conn.is_object()
    {
        return Err(Error::invalid_input("Expected a connection object").into());
    }
    if let Some(secret) = secret {
        let conn = body
            .get_mut("connection")
            .ok_or_else(|| Error::invalid_input("Supply connection with the credential"))?;
        let slot = if conn.get("base_url").is_some() || conn.get("auth").is_some() {
            match conn["auth"]["mode"].as_str() {
                Some("bearer") => &mut conn["auth"]["token"],
                Some("basic") => &mut conn["auth"]["password"],
                _ if secret.is_empty() => return Ok(body),
                _ => {
                    return Err(Error::invalid_input(
                        "Set connection.auth.mode to basic or bearer",
                    )
                    .into());
                }
            }
        } else {
            &mut conn["password"]
        };
        insert_secret(slot, secret)?;
    }
    Ok(body)
}
