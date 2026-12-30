use super::documents::{DeleteArgs, Input, Output, Target, document_session};
use crate::ui::WriteAction;
use anyhow::{Context, Result};
use clap::{Args, Subcommand};
use logchef_core::Config;
use logchef_core::api::Client;
use serde::Serialize;
use serde_json::json;

use crate::cli::GlobalArgs;

use crate::ui;

#[derive(Args)]
pub struct TeamsArgs {
    #[command(subcommand)]
    command: Option<Command>,
    /// Output format
    #[arg(long, global = true, default_value = "text")]
    output: OutputFormat,
}

#[derive(Subcommand)]
enum Command {
    /// List your teams or, as a global admin, every team
    List {
        #[arg(long)]
        all: bool,
    },
    /// List all team memberships (global admin)
    Memberships,
    /// Get one team
    Get(Target),
    /// Create a team from name and description in JSON
    Create(Input),
    /// Update name or description from JSON
    Update {
        #[command(flatten)]
        team: Target,
        #[command(flatten)]
        input: Input,
    },
    /// Delete a team
    Delete {
        #[command(flatten)]
        team: Target,
        #[command(flatten)]
        delete: DeleteArgs,
    },
    /// Manage team members
    #[command(subcommand)]
    Members(Member),
    /// Link or unlink sources
    #[command(subcommand)]
    Sources(Link),
}

#[derive(Subcommand)]
enum Member {
    List(Target),
    /// Add a human user from a JSON object with user_id and role
    Add {
        #[command(flatten)]
        team: Target,
        #[command(flatten)]
        input: Input,
    },
    /// Set a member's role from JSON
    Update {
        #[command(flatten)]
        team: Target,
        user_id: i64,
        #[command(flatten)]
        input: Input,
    },
    Remove {
        #[command(flatten)]
        team: Target,
        user_id: i64,
        #[command(flatten)]
        delete: DeleteArgs,
    },
}

#[derive(Subcommand)]
enum Link {
    Link {
        #[command(flatten)]
        team: Target,
        source_id: i64,
    },
    Unlink {
        #[command(flatten)]
        team: Target,
        source_id: i64,
        #[command(flatten)]
        delete: DeleteArgs,
    },
}

const KEYS: &[&str] = &["name", "description"];

async fn resolve(c: &Client, target: &Target) -> Result<i64> {
    target
        .resolve("team", c.list_teams(), |t| (t.id, &t.name))
        .await
}

#[derive(Clone, Debug, clap::ValueEnum)]
enum OutputFormat {
    Text,
    Json,
    Jsonl,
    Table,
}

#[derive(Serialize)]
struct TeamOut {
    id: i64,
    name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    role: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    member_count: Option<i32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    description: Option<String>,
}

pub async fn run(args: TeamsArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let write = !matches!(
        args.command,
        None | Some(
            Command::List { .. }
                | Command::Memberships
                | Command::Get(_)
                | Command::Members(Member::List(_))
        )
    );
    let s = document_session(&config, &global, write.then_some("teams:write"))?;
    let c = &s.client;
    let version = global.output_version;
    let output = match args.output {
        OutputFormat::Json | OutputFormat::Jsonl => Output::Json,
        _ => Output::Text,
    };
    match args.command {
        None | Some(Command::List { all: false }) => {}
        Some(Command::List { all: true }) => {
            let data = c.admin_teams().await?;
            return output.show(data, |teams| {
                for team in teams {
                    println!("{}  {}", team.id, team.name)
                }
            });
        }
        Some(Command::Memberships) => return output.value(c.team_memberships().await?),
        Some(Command::Get(team)) => {
            return output.value(c.get_team(resolve(c, &team).await?).await?);
        }
        Some(Command::Create(input)) => {
            return output.mutation(
                version,
                WriteAction::Created,
                c.create_team(&input.read("team", KEYS)?).await?,
                None,
                &[],
            );
        }
        Some(Command::Update { team, input }) => {
            let body = input.read("team", KEYS)?;
            let id = resolve(c, &team).await?;
            let before = output.before(version, c.get_team(id)).await?;
            return output.mutation(
                version,
                WriteAction::Updated,
                c.update_team(id, &body).await?,
                before,
                KEYS,
            );
        }
        Some(Command::Delete { team, delete }) => {
            let id = team
                .resolve("team", async { c.admin_teams().await?.parse() }, |t| {
                    (t.id, &t.name)
                })
                .await?;
            return delete
                .run(&format!("team {id}"), c.delete_team(id), output, version)
                .await;
        }
        Some(Command::Members(member)) => {
            let target = match &member {
                Member::List(team)
                | Member::Add { team, .. }
                | Member::Update { team, .. }
                | Member::Remove { team, .. } => team,
            };
            let id = resolve(c, target).await?;
            return match member {
                Member::List(_) => output.value(c.team_members(id).await?),
                Member::Add { input, .. } => {
                    let body = input.read("member", &["user_id", "role"])?;
                    output.mutation(
                        version,
                        WriteAction::Created,
                        c.add_team_member(id, &body).await?,
                        None,
                        &[],
                    )
                }
                Member::Update { input, user_id, .. } => {
                    let body = input.read("member", &["role"])?;
                    let before =
                        output
                            .before(version, c.team_members(id))
                            .await?
                            .and_then(|rows| {
                                rows.as_array()?
                                    .iter()
                                    .find(|v| v["user_id"] == user_id)
                                    .cloned()
                            });
                    let mut data = c.update_team_member(id, user_id, &body).await?;
                    if version.is_v2() {
                        data.raw["role"] = body["role"].clone();
                        data.raw["user_id"] = json!(user_id);
                        data.raw["team_id"] = json!(id);
                    }
                    output.mutation(version, WriteAction::Updated, data, before, &["role"])
                }
                Member::Remove {
                    delete, user_id, ..
                } => {
                    delete
                        .run(
                            &format!("membership of user {user_id} in team {id}"),
                            c.remove_team_member(id, user_id),
                            output,
                            version,
                        )
                        .await
                }
            };
        }
        Some(Command::Sources(link)) => {
            return match link {
                Link::Link { team, source_id } => output.mutation(
                    version,
                    WriteAction::Created,
                    c.link_team_source(resolve(c, &team).await?, source_id)
                        .await?,
                    None,
                    &[],
                ),
                Link::Unlink {
                    team,
                    source_id,
                    delete,
                } => {
                    let id = resolve(c, &team).await?;
                    delete
                        .run(
                            &format!("link between team {id} and source {source_id}"),
                            c.unlink_team_source(id, source_id),
                            output,
                            version,
                        )
                        .await
                }
            };
        }
    }

    let teams = s
        .client
        .list_teams()
        .await
        .context("Failed to list teams")?;
    if teams.is_empty() {
        ui::print_empty_list(
            global.output_version,
            matches!(args.output, OutputFormat::Json),
            matches!(args.output, OutputFormat::Jsonl),
            "No teams available.",
        );
        return Ok(());
    }

    let rows: Vec<TeamOut> = teams
        .into_iter()
        .map(|t| TeamOut {
            id: t.id,
            name: t.name,
            role: t.role,
            member_count: t.member_count,
            description: t.description,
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
                "{:<4} {:<24} {:<12} {:<8} DESCRIPTION",
                "ID", "NAME", "ROLE", "MEMBERS"
            );
            println!("{}", "-".repeat(70));
            for row in &rows {
                let role = row.role.as_deref().unwrap_or("-");
                let members = row
                    .member_count
                    .map(|v| v.to_string())
                    .unwrap_or_else(|| "-".to_string());
                let desc = row.description.as_deref().unwrap_or("");
                let desc_truncated = ui::truncate(desc, 38);

                println!(
                    "{:<4} {:<24} {:<12} {:<8} {}",
                    row.id,
                    ui::truncate(&row.name, 24),
                    ui::truncate(role, 12),
                    members,
                    desc_truncated
                );
            }
            println!("\n{} teams", rows.len());
        }
    }

    Ok(())
}
