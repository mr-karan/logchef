#[macro_use]
mod output;

mod banner;
mod cli;
mod commands;
mod env_flags;
mod session;
mod ui;
mod update;

use clap::{CommandFactory, FromArgMatches};

#[tokio::main]
async fn main() {
    let matches = cli::Cli::command().get_matches();
    let cli = cli::Cli::from_arg_matches(&matches).unwrap_or_else(|err| err.exit());
    let quiet = cli.quiet;
    let output_version = cli.output_version;
    let json_output = ui::wants_json_output(&matches, output_version);
    if let Err(err) = cli.run().await {
        ui::report_error(&err, quiet, json_output, output_version);
        std::process::exit(ui::exit_code(&err, output_version));
    }
}
