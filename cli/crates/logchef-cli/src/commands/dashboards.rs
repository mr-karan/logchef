use anyhow::{Context, Result};
use clap::{Args, Subcommand};
use logchef_core::api::{DASHBOARD_FEATURES, Dashboard, DashboardSummary};
use logchef_core::{Config, Error};
use serde_json::Value;

use super::documents::{DeleteArgs, Input, Output, RevisionInput, Target, require_token};
use crate::cli::GlobalArgs;
use crate::session;
use crate::ui::{self, WriteAction};

#[derive(Args)]
#[command(
    after_help = "Writes require an API token with dashboards:write. OAuth sign-in can only write alerts.

  logchef dashboards list --output json
  logchef dashboards export 7 > dashboard.json
  logchef dashboards update 7 -f dashboard.json"
)]
pub struct DashboardsArgs {
    #[command(subcommand)]
    command: DashboardsCommand,
    #[arg(long, global = true, default_value = "text")]
    output: Output,
}

#[derive(Subcommand)]
enum DashboardsCommand {
    /// List visible dashboards without loading panels
    List,
    /// Inspect a dashboard. Use --output json to see the panels
    Get(Target),
    /// Print an editable JSON document with its revision
    Export(Target),
    /// Create from name, description and panels (API token with dashboards:write)
    Create(Input),
    /// Replace the whole document from an export (API token with dashboards:write)
    Update {
        #[command(flatten)]
        dashboard: Target,
        #[command(flatten)]
        input: RevisionInput,
    },
    /// Delete a dashboard and its scheduled reports (API token with dashboards:write)
    Delete {
        #[command(flatten)]
        dashboard: Target,
        #[command(flatten)]
        delete: DeleteArgs,
    },
}

const EDITABLE: &[&str] = &["name", "description", "panels"];

fn summary(d: Dashboard) {
    println!("Dashboard {}: {} (revision {})", d.id, d.name, d.revision);
}

fn check_panels(body: &Value) -> Result<()> {
    let panels = &body["panels"];
    if body["corrupt"] == true || body["panels_corrupt"] == true || !panels.is_object() {
        return Err(Error::invalid_input("This dashboard has missing or unreadable panels").into());
    }
    if panels["panels"]
        .as_array()
        .is_some_and(|rows| rows.iter().any(|p| p["locked"] == true))
    {
        return Err(Error::invalid_input(
            "Locked panels are redacted. Use a token with access to every panel.",
        )
        .into());
    }
    if let Some(features) = panels["features"].as_array() {
        for feature in features {
            if !DASHBOARD_FEATURES.split(',').any(|known| feature == known) {
                return Err(Error::invalid_input(format!(
                    "Unsupported dashboard feature {feature}. Upgrade the CLI before editing."
                ))
                .into());
            }
        }
    }
    Ok(())
}

fn export(mut body: Value) -> Result<()> {
    check_panels(&body)?;
    let fields = body.as_object_mut().unwrap();
    for key in [
        "id",
        "created_by",
        "created_by_name",
        "created_by_email",
        "created_at",
        "updated_at",
        "can_edit",
        "corrupt",
        "panels_corrupt",
        "min_schema",
    ] {
        fields.remove(key);
    }
    if let Some(key) = fields
        .keys()
        .find(|key| key.as_str() != "revision" && !EDITABLE.contains(&key.as_str()))
    {
        return Err(Error::invalid_input(format!(
            "Cannot export unknown dashboard field '{key}' safely. Upgrade the CLI before editing."
        ))
        .into());
    }
    println!("{}", serde_json::to_string_pretty(&body)?);
    Ok(())
}

pub async fn run(args: DashboardsArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let client = &s.client;
    let version = global.output_version;
    let output = args.output;
    if !matches!(
        args.command,
        DashboardsCommand::Get(_) | DashboardsCommand::List | DashboardsCommand::Export(_)
    ) {
        require_token(&s, &global, "dashboards:write")?;
    }
    let resolve = async |dashboard: Target| {
        dashboard
            .resolve(
                "Dashboard",
                async { client.list_dashboards().await?.parse() },
                |d| (d.id, &d.name),
            )
            .await
    };
    match args.command {
        DashboardsCommand::List => output.show(client.list_dashboards().await?, |dashboards| {
            print!("{}", render(&dashboards))
        }),
        DashboardsCommand::Get(target) => {
            output.show(client.get_dashboard(resolve(target).await?).await?, summary)
        }
        DashboardsCommand::Export(target) => {
            export(client.get_dashboard(resolve(target).await?).await?.raw)
        }
        DashboardsCommand::Create(input) => {
            let body = input.read("dashboard", EDITABLE)?;
            check_panels(&body)?;
            output.write(
                version,
                WriteAction::Created,
                client.create_dashboard(&body).await?,
                None,
                &[],
                summary,
            )
        }
        DashboardsCommand::Update { dashboard, input } => {
            let body = input.read("dashboard update", EDITABLE)?;
            check_panels(&body)?;
            let id = resolve(dashboard).await?;
            let before = output.before(version, client.get_dashboard(id)).await?;
            output.write(
                version,
                WriteAction::Updated,
                client.update_dashboard(id, &body).await?,
                before,
                EDITABLE,
                summary,
            )
        }
        DashboardsCommand::Delete { dashboard, delete } => {
            let id = resolve(dashboard).await?;
            delete
                .run(
                    &format!("dashboard {id} and its reports"),
                    client.delete_dashboard(id),
                    output,
                    version,
                )
                .await
        }
    }
}
fn render(dashboards: &[DashboardSummary]) -> String {
    if dashboards.is_empty() {
        return "No dashboards found.\n".to_owned();
    }
    let mut out = format!(
        "{:<6} {:<32} {:<6} {:<4} {:<24} {:<4} UPDATED (UTC)\n{}\n",
        "ID",
        "NAME",
        "PANELS",
        "TABS",
        "KINDS",
        "EDIT",
        "-".repeat(96)
    );
    for d in dashboards {
        let kinds = if d.corrupt {
            "corrupt".to_owned()
        } else {
            d.panel_types.join(",")
        };
        out.push_str(&format!(
            "{:<6} {:<32} {:<6} {:<4} {:<24} {:<4} {}\n",
            d.id,
            ui::truncate(&d.name, 32),
            d.panel_count,
            d.tab_count,
            ui::truncate(&kinds, 24),
            if d.can_edit { "yes" } else { "no" },
            d.updated_at.format("%Y-%m-%d %H:%M")
        ));
    }
    out
}
