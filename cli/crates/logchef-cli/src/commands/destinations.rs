use super::{
    documents::{DeleteArgs, Output, Target, document_session},
    secret_input::{SecretInput, insert_secret},
};
use crate::{
    cli::GlobalArgs,
    ui::{self, WriteAction},
};
use anyhow::Result;
use clap::{Args, Subcommand};
use logchef_core::{
    Config, Error,
    api::{Client, Destination},
};
use serde_json::{Value, json};

#[derive(Args)]
pub struct DestinationsArgs {
    #[command(subcommand)]
    command: Command,
    #[arg(long, global = true, default_value = "text")]
    output: Output,
}

#[derive(Subcommand)]
enum Command {
    /// List available destinations
    List,
    /// Create a notification destination from JSON
    Create(SecretInput),
    /// Replace a destination. Omit secret to keep the current credential.
    Update {
        #[command(flatten)]
        target: Target,
        #[command(flatten)]
        input: SecretInput,
    },
    /// Delete a notification destination
    Delete {
        #[command(flatten)]
        target: Target,
        #[command(flatten)]
        delete: DeleteArgs,
    },
    /// Send a real test message to every target of a saved or unsaved destination
    Test {
        /// Saved destination ID. Omit to test a JSON definition.
        #[arg(long,conflicts_with_all=["file","secret_file","secret_stdin"])]
        id: Option<i64>,
        #[command(flatten)]
        input: SecretInput,
    },
}

const KEYS: &[&str] = &["name", "type", "scope", "team_id", "config", "is_active"];

fn definition(input: SecretInput) -> Result<Value> {
    let (mut body, secret) = input.read("destination", &[KEYS, &["secret"]].concat())?;
    if let Some(secret) = secret {
        insert_secret(&mut body["secret"], secret)?;
    }
    Ok(body)
}

async fn resolve(c: &Client, target: &Target) -> Result<i64> {
    target
        .resolve(
            "destination",
            async { c.list_destinations().await?.parse() },
            |d: &Destination| (d.id, &d.name),
        )
        .await
}

pub async fn run(args: DestinationsArgs, global: GlobalArgs) -> Result<()> {
    let version = global.output_version;
    let output = args.output;
    let scope = (!matches!(args.command, Command::List)).then_some("destinations:write");
    let s = document_session(&Config::load()?, &global, scope)?;
    let c = &s.client;
    match args.command {
        Command::List => output.show(c.list_destinations().await?, |list| {
            print!("{}", render(&list))
        }),
        Command::Create(input) => output.mutation(
            version,
            WriteAction::Created,
            c.create_destination(&definition(input)?).await?,
            None,
            &[],
        ),
        Command::Update { target, input } => {
            let body = definition(input)?;
            let id = resolve(c, &target).await?;
            let before = output
                .before_item(version, c.list_destinations(), id)
                .await?;
            output.mutation(
                version,
                WriteAction::Updated,
                c.update_destination(id, &body).await?,
                before,
                KEYS,
            )
        }
        Command::Delete { target, delete } => {
            let id = resolve(c, &target).await?;
            delete
                .run(
                    &format!("destination {id}"),
                    c.delete_destination(id),
                    output,
                    version,
                )
                .await
        }
        Command::Test { id, input } => {
            let body = match id {
                Some(id) => json!({"id":id}),
                None => definition(input)?,
            };
            let data = c.test_destination(&body).await?;
            if data.raw["ok"] == false {
                return Err(Error::other("Test delivery failed for one or more targets").into());
            }
            output.mutation(version, WriteAction::Sent, data, None, &[])
        }
    }
}

fn render(destinations: &[Destination]) -> String {
    if destinations.is_empty() {
        return "No notification destinations found.\n".to_owned();
    }
    let mut out = format!(
        "{:<6} {:<30} {:<12} {:<8} {:<6} ACTIVE\n{}\n",
        "ID",
        "NAME",
        "TYPE",
        "SCOPE",
        "TEAM",
        "-".repeat(72)
    );
    for d in destinations {
        out.push_str(&format!(
            "{:<6} {:<30} {:<12} {:<8} {:<6} {}\n",
            d.id,
            ui::truncate(&d.name, 30),
            d.kind,
            d.scope,
            d.team_id.map_or("-".to_owned(), |id| id.to_string()),
            if d.is_active { "yes" } else { "no" }
        ));
    }
    out
}
