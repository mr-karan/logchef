use super::documents::{Output, SourceArgs};
use crate::{cli::GlobalArgs, session, ui::WriteAction};
use anyhow::Result;
use clap::Args;
use logchef_core::{Config, Error, api::Client};
use serde_json::json;
use std::collections::BTreeMap;

#[derive(Args)]
pub struct MetaArgs {
    #[arg(long, default_value = "text")]
    output: Output,
}

pub async fn meta(args: MetaArgs, global: GlobalArgs) -> Result<()> {
    let ctx = session::resolve(&Config::load()?, &global)?.ctx;
    let client = Client::with_headers(&ctx.server_url, ctx.timeout_secs, ctx.headers)?;
    args.output.value(client.server_meta().await?)
}

#[derive(Args)]
pub struct ContextArgs {
    #[command(flatten)]
    source: SourceArgs,
    /// RFC3339 timestamp or Unix milliseconds
    timestamp: String,
    #[arg(long, default_value_t = 10)]
    before: u32,
    #[arg(long, default_value_t = 10)]
    after: u32,
    #[arg(long, default_value_t = 0)]
    before_offset: u32,
    #[arg(long, default_value_t = 0)]
    after_offset: u32,
    #[arg(long)]
    exclude_boundary: bool,
    /// Loki stream labels as a JSON object
    #[arg(long)]
    stream_labels: Option<String>,
    #[arg(long, default_value = "text")]
    output: Output,
}

pub async fn context(args: ContextArgs, global: GlobalArgs) -> Result<()> {
    let s = session::authed(&Config::load()?, &global)?;
    let (team, id) = args.source.resolve(&s, global.output_version).await?;
    let mut body = json!({"before_limit":args.before,"after_limit":args.after,"before_offset":args.before_offset,"after_offset":args.after_offset,"exclude_boundary":args.exclude_boundary});
    if let Ok(ms) = args.timestamp.parse::<i64>() {
        body["timestamp"] = ms.into();
    } else {
        body["timestamp_rfc3339"] = args.timestamp.into();
    }
    if let Some(labels) = args.stream_labels {
        let labels: BTreeMap<String, String> = serde_json::from_str(&labels)
            .map_err(|_| Error::invalid_input("Expected a JSON object of string labels"))?;
        body["stream_labels"] = json!(labels);
    }
    args.output
        .value(s.client.log_context(team, id, &body).await?)
}

#[derive(Args)]
pub struct CancelArgs {
    #[command(flatten)]
    source: SourceArgs,
    query_id: String,
    #[arg(long, default_value = "text")]
    output: Output,
}

pub async fn cancel(args: CancelArgs, global: GlobalArgs) -> Result<()> {
    let s = session::authed(&Config::load()?, &global)?;
    let (team, id) = args.source.resolve(&s, global.output_version).await?;
    let data = s.client.cancel_query(team, id, &args.query_id).await?;
    args.output
        .mutation(global.output_version, WriteAction::Updated, data, None, &[])
}
