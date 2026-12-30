use super::documents::Output;
use crate::{cli::GlobalArgs, session};
use anyhow::Result;
use clap::{Args, Subcommand};
use logchef_core::Config;

#[derive(Args)]
pub struct ProvisioningArgs {
    #[command(subcommand)]
    command: Command,
}
#[derive(Subcommand)]
enum Command {
    /// Export JSON with secret references (global admin, settings:read)
    Export {
        #[arg(long, default_value = "json")]
        output: Output,
    },
}
pub async fn run(args: ProvisioningArgs, global: GlobalArgs) -> Result<()> {
    let Command::Export { output } = args.command;
    let s = session::authed(&Config::load()?, &global)?;
    output.value(s.client.export_provisioning().await?)
}
