use anyhow::{Context, Result};
use clap::{Args, Subcommand};
use logchef_core::Config;
use logchef_core::api::QueryShare;

use super::documents::{DeleteArgs, Input, Output, SourceArgs, document_session};
use crate::cli::GlobalArgs;
use crate::ui::WriteAction;

#[derive(Args)]
#[command(
    after_help = "Writes require an API token with query_shares:write. OAuth sign-in can only write alerts.

  logchef shares create -t 2 -S 7 -f share.json --output json
  logchef shares get TOKEN
  logchef shares delete TOKEN --yes"
)]
pub struct SharesArgs {
    #[command(subcommand)]
    command: Command,
    #[arg(long, global = true, default_value = "text")]
    output: Output,
}

#[derive(Subcommand)]
enum Command {
    /// Share a query from payload and optional expires_in_seconds (API token with query_shares:write)
    Create {
        #[command(flatten)]
        source: SourceArgs,
        #[command(flatten)]
        input: Input,
    },
    /// Get a query share by its token. Use --output json for the full payload
    Get {
        #[arg(allow_hyphen_values = true)]
        share_token: String,
    },
    /// Revoke a share link (API token with query_shares:write)
    Delete {
        #[arg(allow_hyphen_values = true)]
        share_token: String,
        #[command(flatten)]
        delete: DeleteArgs,
    },
}

fn summary(share: QueryShare) {
    println!(
        "Query share {} (source {}, expires {})",
        share.share_url.as_deref().unwrap_or(&share.token),
        share.source_id,
        share.expires_at
    );
}

pub async fn run(args: SharesArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let write = !matches!(args.command, Command::Get { .. });
    let s = document_session(&config, &global, write.then_some("query_shares:write"))?;
    let version = global.output_version;
    match args.command {
        Command::Create { source, input } => {
            let body = input.read("query share", &["payload", "expires_in_seconds"])?;
            let (team, source) = source.resolve(&s, version).await?;
            let share = s.client.create_query_share(team, source, &body).await?;
            args.output
                .write(version, WriteAction::Created, share, None, &[], summary)
        }
        Command::Get { share_token } => args
            .output
            .show(s.client.get_query_share(&share_token).await?, summary),
        Command::Delete {
            share_token,
            delete,
        } => {
            delete
                .run(
                    "query share",
                    s.client.delete_query_share(&share_token),
                    args.output,
                    version,
                )
                .await
        }
    }
}
