use anyhow::{Context, Result};
use clap::Args;
use logchef_core::Config;
use logchef_core::api::{TranslateRequest, ValidateRequest};
use logchef_core::cache::Cache;
use logchef_core::timerange::ResolvedTimeRange;
use serde::Serialize;

use crate::cli::GlobalArgs;
use crate::commands::query::parse_time_range;
use crate::commands::{resolve_source, resolve_team};
use crate::session;
use crate::ui;

#[derive(Args)]
#[command(after_help = "EXAMPLES:
  # See the ClickHouse SQL / LogsQL / LogQL a LogchefQL filter compiles to
  logchef explain 'level=\"error\" and service=\"api\"' -t platform -S app-logs

  # Validate a filter's syntax in a script (exit stays 0; check the JSON)
  logchef explain 'status>=500' --output json | jq '.valid'

  # See the query an aggregation compiles to, over the last 6 hours
  logchef explain 'level=\"error\" | count() by service' -s 6h")]
pub struct ExplainArgs {
    /// LogchefQL query to translate (e.g. `level="error" and service="api"`)
    query: String,

    /// Team ID or name
    #[arg(long, short = 't')]
    team: Option<String>,

    /// Source ID or name
    #[arg(long, short = 'S')]
    source: Option<String>,

    /// Bucket size of a `by time` aggregation key that has no window of its
    /// own, such as 1m, 5m or 1h.
    #[arg(long)]
    interval: Option<String>,

    /// Compile over this relative window (e.g. 15m, 1h, 24h). Without a
    /// window a filter compiles alone, and an aggregation over the
    /// context's default since.
    #[arg(long, short = 's', conflicts_with = "from")]
    since: Option<String>,

    /// Compile over an absolute window from this time: an RFC3339 instant,
    /// or YYYY-MM-DD HH:MM:SS in the effective timezone. Requires --to.
    #[arg(long, requires = "to")]
    from: Option<String>,

    /// End of the absolute window, in the same forms as --from.
    #[arg(long, requires = "from")]
    to: Option<String>,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Clone, Debug, clap::ValueEnum)]
enum OutputFormat {
    Text,
    Json,
    Jsonl,
}

#[derive(Serialize)]
struct JsonOutput<'a> {
    query: &'a str,
    valid: bool,
    generated_query: &'a str,
    generated_query_language: Option<&'a str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    error: Option<&'a logchef_core::api::QueryParseError>,
    #[serde(skip_serializing_if = "Option::is_none")]
    aggregation: Option<&'a logchef_core::api::AggregationInfo>,
    warnings: &'a [String],
}

pub async fn run(args: ExplainArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let (client, ctx) = (&s.client, &s.ctx);

    let mut cache = Cache::new(&ctx.server_url);
    let team = args.team.or_else(|| ctx.defaults.team_with_env());
    let source = args.source.or_else(|| ctx.defaults.source_with_env());

    let team_id = resolve_team(client, &mut cache, team, global.output_version).await?;
    let source_id =
        resolve_source(client, &mut cache, team_id, source, global.output_version).await?;

    // Without a window, translate alone: this reports the engine-agnostic
    // translation (filter conditions for ClickHouse, native LogsQL for
    // VictoriaLogs, LogQL for Loki) without executing anything.
    let mut request = TranslateRequest {
        variables: Vec::new(),
        query: args.query.clone(),
        start_time: None,
        end_time: None,
        timezone: None,
        limit: None,
        interval: args.interval.clone(),
    };
    let tz = ctx.defaults.timezone.as_deref();
    if args.since.is_some() || args.from.is_some() {
        let since = args.since.as_deref().unwrap_or(&ctx.defaults.since);
        set_range(
            &mut request,
            parse_time_range(since, args.from.as_deref(), args.to.as_deref(), tz)?,
        );
    }
    let mut translate = client
        .translate_logchefql(team_id, source_id, &request)
        .await
        .context("Failed to translate query")?;

    // An aggregation compiles against a time range: ClickHouse builds the
    // SELECT only with one, and VictoriaLogs aligns buckets to its timezone.
    // Ask again over the range that `logchef query` uses by default.
    if translate.aggregation.is_some()
        && translate.full_sql.is_empty()
        && request.start_time.is_none()
    {
        set_range(
            &mut request,
            parse_time_range(&ctx.defaults.since, None, None, tz)?,
        );
        translate = client
            .translate_logchefql(team_id, source_id, &request)
            .await
            .context("Failed to translate query")?;
    }

    // The validate endpoint is the authoritative syntax check.
    let validate = client
        .validate_logchefql(
            team_id,
            source_id,
            &ValidateRequest {
                query: args.query.clone(),
            },
        )
        .await
        .context("Failed to validate query")?;

    let valid = translate.valid && validate.valid;
    let error = validate.error.as_ref().or(translate.error.as_ref());

    let output = JsonOutput {
        query: &args.query,
        valid,
        generated_query: translate.generated_query(),
        generated_query_language: translate.generated_query_language.as_deref(),
        error,
        aggregation: translate.aggregation.as_ref(),
        warnings: &translate.warnings,
    };
    match args.output {
        OutputFormat::Json => println!("{}", serde_json::to_string_pretty(&output)?),
        OutputFormat::Jsonl => println!("{}", serde_json::to_string(&output)?),
        OutputFormat::Text => {
            if !global.quiet {
                for warning in &translate.warnings {
                    eprintln!("Warning: {warning}");
                }
            }
            if valid {
                println!("Valid: yes");
            } else {
                println!("Valid: no");
                if let Some(err) = error {
                    print!("Error: {}", err.message);
                    if let Some(pos) = &err.position {
                        print!(" (line {}, column {})", pos.line, pos.column);
                    }
                    println!();
                }
                return Ok(());
            }

            let generated = translate.generated_query();
            println!("\nGenerated {}:", translate.language_label());
            if generated.trim().is_empty() {
                println!("  (no filter - matches all logs)");
            } else {
                let rendered = ui::highlight_query(
                    generated,
                    translate.generated_query_language.as_deref(),
                    ui::human(global.quiet),
                );
                println!("  {}", rendered);
            }
        }
    }

    Ok(())
}

fn set_range(request: &mut TranslateRequest, range: ResolvedTimeRange) {
    request.start_time = Some(range.start);
    request.end_time = Some(range.end);
    request.timezone = Some(range.timezone);
}
