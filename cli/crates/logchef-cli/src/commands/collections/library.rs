use anyhow::{Context, Result};
use clap::{Args, Subcommand};
use logchef_core::api::{Client, Collection, CollectionLink, CollectionMessage};
use logchef_core::{Config, Error};
use serde_json::Value;

use crate::cli::GlobalArgs;
use crate::commands::documents::{DeleteArgs, Input, Output, Target, document_session};
use crate::commands::{changes_to_json, diff_json_fields};
use crate::ui::{WriteAction, WriteEnvelope, print_write};

#[derive(Subcommand)]
pub(super) enum Command {
    /// Inspect shared pins and editors as a global admin
    LinksReport,
    /// List personal and shared collections
    List,
    /// Get a collection by ID or exact name
    Get(Target),
    /// Create a shared collection with name and description (API token with collections:write)
    Create(Input),
    /// Replace name and description (API token with collections:write)
    Update(Add),
    /// Delete a shared collection (API token with collections:write)
    Delete {
        #[command(flatten)]
        collection: Target,
        #[command(flatten)]
        delete: DeleteArgs,
    },
    /// List links with items COLLECTION, or add, convert and remove links
    Items(Group<ItemCommand>),
    /// List direct members with members COLLECTION, or manage their roles
    Members(Group<MemberCommand>),
    /// List team access with teams COLLECTION, or add and remove teams
    Teams(Group<TeamCommand>),
}

#[derive(Args)]
#[command(args_conflicts_with_subcommands = true)]
pub(super) struct Group<C: Subcommand> {
    #[arg(required = true)]
    collection: Option<String>,
    #[command(flatten)]
    flags: crate::commands::IdentifierFlags,
    #[command(subcommand)]
    action: Option<C>,
}

#[derive(Args)]
pub(super) struct Add {
    #[command(flatten)]
    collection: Target,
    #[command(flatten)]
    input: Input,
}

#[derive(Args)]
pub(super) struct Update {
    #[command(flatten)]
    collection: Target,
    /// Saved query or user ID
    child_id: i64,
    #[command(flatten)]
    input: Input,
}

#[derive(Args)]
pub(super) struct Remove {
    #[command(flatten)]
    collection: Target,
    /// Saved query, user or team ID
    child_id: i64,
    #[command(flatten)]
    delete: DeleteArgs,
}

#[derive(Subcommand)]
pub(super) enum ItemCommand {
    /// Link saved_query_id with kind pin (default) or managed and optional sort_order (API token with collections:write)
    Add(Add),
    /// Change kind to pin or managed (API token with collections:write)
    Update(Update),
    /// Unlink a saved query (API token with collections:write)
    Remove(Remove),
}

#[derive(Subcommand)]
pub(super) enum MemberCommand {
    /// Add a user_id with role member, editor or owner (API token with collections:write)
    Add(Add),
    /// Replace a user's role (API token with collections:write)
    Update(Update),
    /// Remove a direct member (API token with collections:write)
    Remove(Remove),
}

#[derive(Subcommand)]
pub(super) enum TeamCommand {
    /// Share with team_id (API token with collections:write)
    Add(Add),
    /// Revoke a team's access (API token with collections:write)
    Remove(Remove),
}

fn summary(c: Collection) {
    println!(
        "Collection {}: {} ({} items, {})",
        c.id, c.name, c.item_count, c.caller_role
    );
}
fn link(c: CollectionLink) {
    println!(
        "{} link to query {} in collection {}",
        c.kind, c.saved_query_id, c.collection_id
    );
}
fn message(m: CollectionMessage) {
    println!("{}", m.message);
}

async fn resolve(client: &Client, target: Target) -> Result<i64> {
    target
        .resolve(
            "Collection",
            async { client.list_collections().await?.parse() },
            |c| (c.id, &c.name),
        )
        .await
}

fn row(rows: Option<Value>, field: &str, id: i64) -> Option<Value> {
    rows?
        .as_array()?
        .iter()
        .find(|row| row.pointer(field) == Some(&Value::from(id)))
        .cloned()
}

pub(super) async fn run(command: Command, output: Output, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let write = !matches!(
        &command,
        Command::List
            | Command::LinksReport
            | Command::Get(_)
            | Command::Items(Group { action: None, .. })
            | Command::Teams(Group { action: None, .. })
            | Command::Members(Group { action: None, .. })
    );
    let s = document_session(&config, &global, write.then_some("collections:write"))?;
    let client = &s.client;
    let version = global.output_version;
    let fields = &["name", "description"];
    let collection_id = async |target| resolve(client, target).await;
    let list_id = async |collection: Option<String>, flags| {
        let value =
            collection.ok_or_else(|| Error::invalid_input("Provide a collection ID or name"))?;
        collection_id(Target { value, flags }).await
    };
    match command {
        Command::LinksReport => output.value(client.collection_links_report().await?),
        Command::List => output.show(client.list_collections().await?, |list| {
            for c in list {
                summary(c)
            }
        }),
        Command::Get(target) => output.show(
            client.get_collection(collection_id(target).await?).await?,
            summary,
        ),
        Command::Items(Group {
            action: None,
            collection,
            flags,
        }) => output.show(
            client
                .list_collection_items(list_id(collection, flags).await?)
                .await?,
            |items| {
                for i in items {
                    println!(
                        "{}  {}  {}  runnable={}",
                        i.query.id, i.query.name, i.kind, i.runnable
                    )
                }
            },
        ),
        Command::Members(Group {
            action: None,
            collection,
            flags,
        }) => output.show(
            client
                .list_collection_members(list_id(collection, flags).await?)
                .await?,
            |members| {
                for m in members {
                    println!("{}  {}  {}", m.user_id, m.email, m.role)
                }
            },
        ),
        Command::Teams(Group {
            action: None,
            collection,
            flags,
        }) => output.show(
            client
                .list_collection_teams(list_id(collection, flags).await?)
                .await?,
            |teams| {
                for t in teams {
                    println!("{}  {}", t.team_id, t.team_name)
                }
            },
        ),
        Command::Create(input) => {
            let body = input.read("collection", fields)?;
            output.write(
                version,
                WriteAction::Created,
                client.create_collection(&body).await?,
                None,
                &[],
                summary,
            )
        }
        Command::Update(args) => {
            let body = args.input.read("collection", fields)?;
            let id = collection_id(args.collection).await?;
            let before = output.before(version, client.get_collection(id)).await?;
            output.write(
                version,
                WriteAction::Updated,
                client.update_collection(id, &body).await?,
                before,
                fields,
                summary,
            )
        }
        Command::Delete { collection, delete } => {
            let id = collection_id(collection).await?;
            delete
                .run(
                    &format!("collection {id}"),
                    client.delete_collection(id),
                    output,
                    version,
                )
                .await
        }
        Command::Items(Group {
            action: Some(action),
            ..
        }) => match action {
            ItemCommand::Add(args) => {
                let body = args
                    .input
                    .read("item", &["saved_query_id", "kind", "sort_order"])?;
                let id = collection_id(args.collection).await?;
                let (data, created) = client.add_collection_item(id, &body).await?;
                let action = if created {
                    WriteAction::Created
                } else {
                    WriteAction::Unchanged
                };
                output.write(version, action, data, None, &[], link)
            }
            ItemCommand::Update(args) => {
                let body = args.input.read("item update", &["kind"])?;
                let id = collection_id(args.collection).await?;
                let query = args.child_id;
                let before = output
                    .before(version, client.list_collection_items(id))
                    .await?;
                let old = row(before, "/query/id", query);
                let data = client.update_collection_item(id, query, &body).await?;
                let action = if old.as_ref().is_some_and(|r| r["kind"] == data.raw["kind"]) {
                    WriteAction::Unchanged
                } else {
                    WriteAction::Updated
                };
                output.write(version, action, data, old, &["kind"], link)
            }
            ItemCommand::Remove(args) => {
                let id = collection_id(args.collection).await?;
                let query = args.child_id;
                args.delete
                    .run(
                        &format!("link to query {query} in collection {id}"),
                        client.remove_collection_item(id, query),
                        output,
                        version,
                    )
                    .await
            }
        },
        Command::Members(Group {
            action: Some(action),
            ..
        }) => match action {
            MemberCommand::Add(args) => {
                let body = args.input.read("member", &["user_id", "role"])?;
                let id = collection_id(args.collection).await?;
                output.write(
                    version,
                    WriteAction::Created,
                    client.add_collection_member(id, &body).await?,
                    None,
                    &[],
                    message,
                )
            }
            MemberCommand::Update(args) => {
                let body = args.input.read("member update", &["role"])?;
                let id = collection_id(args.collection).await?;
                let user = args.child_id;
                let before = output
                    .before(version, client.list_collection_members(id))
                    .await?;
                let data = client.update_collection_member(id, user, &body).await?;
                // The server returns only a message, so compare the previous role to the requested one.
                let changes = row(before, "/user_id", user)
                    .map(|old| changes_to_json(&diff_json_fields(&old, &body, &["role"])));
                match output {
                    Output::Text => output.show(data, message),
                    Output::Json => print_write(
                        version,
                        data.raw.clone(),
                        WriteEnvelope::new(WriteAction::Updated, false, data.raw)
                            .with_changes(changes),
                    ),
                }
            }
            MemberCommand::Remove(args) => {
                let id = collection_id(args.collection).await?;
                let user = args.child_id;
                args.delete
                    .run(
                        &format!("member {user} from collection {id}"),
                        client.remove_collection_member(id, user),
                        output,
                        version,
                    )
                    .await
            }
        },
        Command::Teams(Group {
            action: Some(action),
            ..
        }) => match action {
            TeamCommand::Add(args) => {
                let body = args.input.read("team", &["team_id"])?;
                let id = collection_id(args.collection).await?;
                output.write(
                    version,
                    WriteAction::Created,
                    client.add_collection_team(id, &body).await?,
                    None,
                    &[],
                    message,
                )
            }
            TeamCommand::Remove(args) => {
                let id = collection_id(args.collection).await?;
                let team = args.child_id;
                args.delete
                    .run(
                        &format!("team {team} from collection {id}"),
                        client.remove_collection_team(id, team),
                        output,
                        version,
                    )
                    .await
            }
        },
    }
}
