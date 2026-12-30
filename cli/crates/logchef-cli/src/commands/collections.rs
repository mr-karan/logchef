mod library;

use anyhow::{Context, Result};
use chrono::{Duration, TimeZone, Utc};
use clap::Args;
use logchef_core::Config;
use logchef_core::api::{
    AggregationInfo, Client, Column, QueryRequest, QueryStats, SavedQuery, SavedQueryContent,
    SqlQueryRequest,
};
use logchef_core::cache::{
    Cache, Identifier, IdentifierMode, parse_identifier, parse_identifier_with_mode,
};
use logchef_core::highlight::{
    FormatOptions, HighlightOptions, Highlighter, format_log_entry_with_options,
};
use logchef_core::timerange::{TimeInput, resolve_time_range};
use serde::Serialize;

use crate::cli::{GlobalArgs, OutputVersion};
use crate::commands::prompt::{pick, prompt_source, prompt_team};
use crate::commands::{IdentifierFlags, query, resolve_name, resolve_source, resolve_team};
use crate::session;
use crate::ui;

#[derive(Args)]
#[command(
    after_help = "Writes require an API token with collections:write. OAuth sign-in can only write alerts.

  logchef collections list
  logchef collections items 7
  logchef collections items add 7 -f pin.json
  logchef collections members update 7 42 -f role.json

Without a subcommand this still lists or runs saved queries. Use -- before a saved query named like a subcommand."
)]
pub struct CollectionsArgs {
    #[command(subcommand)]
    command: Option<library::Command>,

    /// Legacy saved query name or ID
    #[arg(value_name = "NAME")]
    query: Option<String>,

    #[command(flatten)]
    identifier: IdentifierFlags,

    /// Team ID or name
    #[arg(long, short = 't')]
    team: Option<String>,

    /// Source ID or name
    #[arg(long, short = 'S')]
    source: Option<String>,

    /// Override time range with relative time (e.g., 15m, 1h, 24h),
    /// evaluated against now in the effective timezone: `defaults.timezone`
    /// if configured, otherwise the system's local timezone (see `logchef
    /// config show`).
    #[arg(long, short = 's')]
    since: Option<String>,

    /// Override limit
    #[arg(long, short = 'l')]
    limit: Option<u32>,

    /// Output format
    #[arg(long, global = true, default_value = "text")]
    output: OutputFormat,

    /// Disable syntax highlighting
    #[arg(long)]
    no_highlight: bool,

    /// Hide timestamp column in text output
    #[arg(long)]
    no_timestamp: bool,

    /// Custom highlight rules (format: COLOR:word1,word2)
    #[arg(long = "highlight", value_name = "COLOR:WORDS")]
    highlights: Vec<String>,

    /// Disable specific highlight groups
    #[arg(long = "disable-highlight", value_name = "GROUP")]
    disable_highlights: Vec<String>,

    /// Variable overrides (name=value). Empty clears the default. Repeat for multiselect variables to select multiple values.
    #[arg(long = "var", short = 'V', value_name = "NAME=VALUE")]
    variables: Vec<String>,
}

#[derive(Clone, Debug, clap::ValueEnum)]
enum OutputFormat {
    Text,
    Json,
    Jsonl,
    JsonFlat,
    Table,
    List,
    Msg,
}

#[derive(Serialize)]
struct JsonOutput<'a> {
    logs: &'a [logchef_core::api::LogEntry],
    count: usize,
    stats: &'a QueryStats,
    #[serde(skip_serializing_if = "Option::is_none")]
    query_id: Option<&'a str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    generated_sql: Option<&'a str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    generated_query: Option<&'a str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    generated_query_language: Option<&'a str>,
    columns: &'a [Column],
    #[serde(skip_serializing_if = "Option::is_none")]
    aggregation: Option<&'a AggregationInfo>,
}

pub async fn run(args: CollectionsArgs, global: GlobalArgs) -> Result<()> {
    if let Some(command) = args.command {
        let output = match args.output {
            OutputFormat::Text => super::documents::Output::Text,
            OutputFormat::Json => super::documents::Output::Json,
            _ => {
                return Err(logchef_core::Error::invalid_input(
                    "Collection commands accept --output text or json",
                )
                .into());
            }
        };
        return library::run(command, output, global).await;
    }
    if !global.quiet {
        eprintln!(
            "Deprecated: `logchef collections` lists and runs saved queries; use `logchef saved-queries` instead."
        );
    }

    if args.query.is_none() && (args.identifier.id || args.identifier.name) {
        return Err(logchef_core::Error::invalid_input(
            "--id and --name require a collection identifier",
        )
        .into());
    }

    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let (client, ctx) = (&s.client, &s.ctx);

    let mut cache = Cache::new(&ctx.server_url);
    let default_team = ctx.defaults.team_with_env();
    let default_source = ctx.defaults.source_with_env();

    // Clone args values we need before any potential moves
    let arg_team = args.team.clone();
    let arg_source = args.source.clone();
    let arg_name = args.query.clone();

    // Detect interactive mode
    let is_interactive = arg_name.is_none()
        && arg_team.is_none()
        && arg_source.is_none()
        && default_team.is_none()
        && default_source.is_none()
        && crate::ui::interactive();

    // Resolve team
    let team_id = if is_interactive {
        prompt_team(client, &mut cache).await?
    } else {
        resolve_team(
            client,
            &mut cache,
            arg_team.or(default_team),
            global.output_version,
        )
        .await?
    };

    // Resolve source
    let source_id = if is_interactive {
        prompt_source(client, team_id, &mut cache).await?
    } else {
        resolve_source(
            client,
            &mut cache,
            team_id,
            arg_source.or(default_source),
            global.output_version,
        )
        .await?
    };

    // Fetch collections
    let collections = client
        .list_saved_queries(Some(source_id))
        .await
        .context("Failed to list collections")?;

    // If no name provided (or list output), show the list
    if arg_name.is_none() && !is_interactive {
        return list_collections(&collections, &args, global.output_version);
    }

    // Get the collection to run
    let collection = if is_interactive {
        prompt_collection_interactive(&collections)?
    } else {
        let input = arg_name.as_deref().unwrap();
        select_collection(
            &collections,
            input,
            args.identifier.mode(),
            global.output_version,
        )?
        .clone()
    };

    // Run the collection
    run_collection(
        &config,
        client,
        team_id,
        source_id,
        &collection,
        &args,
        ctx,
        global.quiet,
    )
    .await
}

fn select_collection<'a>(
    collections: &'a [SavedQuery],
    input: &str,
    mode: IdentifierMode,
    output_version: OutputVersion,
) -> Result<&'a SavedQuery> {
    let by_name = |name: &str| {
        let matches: Vec<&SavedQuery> = collections
            .iter()
            .filter(|c| c.name.eq_ignore_ascii_case(name))
            .collect();
        let id = resolve_name(
            "Collection",
            name,
            &matches,
            |c| c.id,
            |c| c.name.clone(),
            output_version,
        )?;
        Ok(collections.iter().find(|c| c.id == id).unwrap())
    };
    if !output_version.is_v2() && mode == IdentifierMode::Auto {
        if collections
            .iter()
            .any(|c| c.name.eq_ignore_ascii_case(input))
        {
            return by_name(input);
        }
        if let Identifier::Id(id) = parse_identifier(input)
            && let Some(found) = collections.iter().find(|c| c.id == id)
        {
            return Ok(found);
        }
        return Err(
            logchef_core::Error::not_found(format!("Collection '{}' not found", input)).into(),
        );
    }
    match parse_identifier_with_mode(input, mode)? {
        Identifier::Id(id) => collections.iter().find(|c| c.id == id).ok_or_else(|| {
            logchef_core::Error::not_found(format!("Collection '{}' not found", id)).into()
        }),
        Identifier::Name(name) => by_name(&name),
    }
}

fn list_collections(
    collections: &[SavedQuery],
    args: &CollectionsArgs,
    output_version: OutputVersion,
) -> Result<()> {
    if collections.is_empty() && !output_version.is_v2() {
        println!("No collections found for this source.");
        return Ok(());
    }

    match args.output {
        OutputFormat::Json => {
            println!("{}", serde_json::to_string_pretty(collections)?);
        }
        OutputFormat::Jsonl => {
            for c in collections {
                println!("{}", serde_json::to_string(c)?);
            }
        }
        OutputFormat::Msg => {
            anyhow::bail!(
                "--output msg is for running collections, not listing. Use --output text|json|jsonl|table."
            );
        }
        OutputFormat::JsonFlat => {
            anyhow::bail!(
                "--output json-flat is for running collections, not listing. Use --output json or jsonl."
            );
        }
        OutputFormat::List | OutputFormat::Text | OutputFormat::Table => {
            if collections.is_empty() {
                println!("No collections found for this source.");
                return Ok(());
            }
            println!("{:<4} {:<30} {:<12} DESCRIPTION", "ID", "NAME", "TYPE");
            println!("{}", "-".repeat(70));
            for c in collections {
                let desc = c.description.as_deref().unwrap_or("");
                println!(
                    "{:<4} {:<30} {:<12} {}",
                    c.id,
                    ui::truncate(&c.name, 28),
                    collection_query_label(c),
                    ui::truncate(desc, 30)
                );
            }
            println!("\n{} collections", collections.len());
        }
    }

    Ok(())
}

fn collection_query_label(collection: &SavedQuery) -> &str {
    match collection.query_language.as_str() {
        "logchefql" => "logchefql",
        "logsql" => "logsql",
        "logql" => "logql",
        _ => "sql",
    }
}

#[allow(clippy::too_many_arguments)]
async fn run_collection(
    config: &Config,
    client: &Client,
    team_id: i64,
    source_id: i64,
    collection: &SavedQuery,
    args: &CollectionsArgs,
    ctx: &logchef_core::config::Context,
    quiet: bool,
) -> Result<()> {
    // Parse the query content
    let content: SavedQueryContent =
        serde_json::from_str(&collection.query_content).context("Failed to parse query content")?;

    let variables = content.query_variables(&args.variables)?;
    let final_query = content.content.clone().unwrap_or_default();

    let (start, end) = if let Some(since) = &args.since {
        // Use override
        let end = Utc::now();
        logchef_core::timerange::calendar_range(since, end, ctx.defaults.timezone.as_deref())
            .map(|result| result.map_err(anyhow::Error::from))
            .unwrap_or_else(|| Ok((end - parse_duration(since)?, end)))?
    } else if let Some(tr) = &content.time_range {
        if let Some(rel) = &tr.relative {
            let end = Utc::now();
            logchef_core::timerange::calendar_range(rel, end, ctx.defaults.timezone.as_deref())
                .map(|result| result.map_err(anyhow::Error::from))
                .unwrap_or_else(|| Ok((end - parse_duration(rel)?, end)))?
        } else if let Some(abs) = &tr.absolute {
            let start = Utc
                .timestamp_millis_opt(abs.start)
                .single()
                .ok_or_else(|| anyhow::anyhow!("Invalid start timestamp"))?;
            let end = Utc
                .timestamp_millis_opt(abs.end)
                .single()
                .ok_or_else(|| anyhow::anyhow!("Invalid end timestamp"))?;
            (start, end)
        } else {
            // Default to last 15 minutes
            let end = Utc::now();
            (end - Duration::minutes(15), end)
        }
    } else {
        // Default to last 15 minutes
        let end = Utc::now();
        (end - Duration::minutes(15), end)
    };
    let limit = args.limit.or(content.limit).unwrap_or(100);

    if !quiet {
        eprintln!(
            "Running collection: {} ({})",
            collection.name,
            collection_query_label(collection)
        );
    }

    let response = if collection.query_language == "logchefql" {
        let time_range = resolve_time_range(
            TimeInput::Rfc3339 { start, end },
            ctx.defaults.timezone.as_deref(),
        );
        let request = QueryRequest {
            variables,
            query: final_query,
            start_time: time_range.start,
            end_time: time_range.end,
            timezone: Some(time_range.timezone),
            limit: Some(limit),
            query_timeout: None,
            interval: None,
        };
        client
            .query_logchefql(team_id, source_id, &request)
            .await
            .context("Query failed")?
    } else {
        let request = SqlQueryRequest::new(
            final_query,
            variables,
            Some(limit),
            Some(30),
            (start, end),
            ctx.defaults.timezone.as_deref(),
        );
        client
            .query_sql(team_id, source_id, &request)
            .await
            .context("Native query failed")?
    };

    let entries = response.entries();

    match args.output {
        OutputFormat::Json => {
            let output = JsonOutput {
                logs: entries,
                count: entries.len(),
                stats: &response.stats,
                query_id: response.query_id.as_deref(),
                generated_sql: response.generated_sql.as_deref(),
                generated_query: response.generated_query(),
                generated_query_language: response.generated_query_language(),
                columns: &response.columns,
                aggregation: response.aggregation.as_ref(),
            };
            println!("{}", serde_json::to_string_pretty(&output)?);
        }
        OutputFormat::Jsonl => {
            for entry in entries {
                println!("{}", serde_json::to_string(entry)?);
            }
            ui::print_stats(
                quiet,
                entries.len(),
                response.stats.execution_time_ms,
                response.stats.rows_read,
            );
        }
        OutputFormat::JsonFlat => {
            print_json_flat(entries)?;
        }
        // An aggregated result has no timestamp or message, so text output
        // prints it as the table.
        OutputFormat::Table | OutputFormat::Text | OutputFormat::List
            if response.aggregation.is_some() =>
        {
            query::print_table(entries, &query::result_columns(&response));
            ui::print_stats(
                quiet,
                entries.len(),
                response.stats.execution_time_ms,
                response.stats.rows_read,
            );
        }
        OutputFormat::Table => {
            query::print_table(entries, &query::result_columns(&response));
            ui::print_stats(
                quiet,
                entries.len(),
                response.stats.execution_time_ms,
                response.stats.rows_read,
            );
        }
        OutputFormat::Msg => {
            query::print_msg(
                entries,
                &response.columns,
                collection.query_language != "logchefql",
            )?;
        }
        OutputFormat::Text | OutputFormat::List => {
            let highlighter = if args.no_highlight || !ui::human(quiet) {
                None
            } else {
                let hl_options = HighlightOptions {
                    adhoc_highlights: parse_highlight_args(&args.highlights),
                    disabled_groups: args.disable_highlights.clone(),
                };
                Highlighter::with_options(&config.highlights, &hl_options).ok()
            };

            let fmt_options = FormatOptions {
                show_timestamp: !args.no_timestamp,
            };

            for entry in entries {
                let line = format_log_entry_with_options(entry, &response.columns, &fmt_options);
                if let Some(ref h) = highlighter {
                    println!("{}", h.highlight(&line));
                } else {
                    println!("{}", line);
                }
            }
            ui::print_stats(
                quiet,
                entries.len(),
                response.stats.execution_time_ms,
                response.stats.rows_read,
            );
        }
    }

    Ok(())
}

fn print_json_flat(entries: &[logchef_core::api::LogEntry]) -> Result<()> {
    for entry in entries {
        println!("{}", serde_json::to_string(&flatten_msg(entry))?);
    }
    Ok(())
}

fn flatten_msg(entry: &logchef_core::api::LogEntry) -> logchef_core::api::LogEntry {
    let mut out = entry.clone();
    if let Some(msg) = entry.get("msg").and_then(|value| value.as_str())
        && let Ok(serde_json::Value::Object(obj)) = serde_json::from_str::<serde_json::Value>(msg)
    {
        for (key, value) in obj {
            out.entry(key).or_insert(value);
        }
    }
    out
}

fn parse_duration(s: &str) -> Result<Duration> {
    let s = s.trim();
    if s.is_empty() {
        return Ok(Duration::minutes(15));
    }

    let (num, unit) = if s.ends_with('m') {
        (s.trim_end_matches('m'), "m")
    } else if s.ends_with('h') {
        (s.trim_end_matches('h'), "h")
    } else if s.ends_with('d') {
        (s.trim_end_matches('d'), "d")
    } else if s.ends_with('w') {
        (s.trim_end_matches('w'), "w")
    } else {
        (s, "m")
    };

    let num: i64 = num.parse().context("Invalid duration number")?;

    match unit {
        "m" => Ok(Duration::minutes(num)),
        "h" => Ok(Duration::hours(num)),
        "d" => Ok(Duration::days(num)),
        "w" => Ok(Duration::weeks(num)),
        _ => Ok(Duration::minutes(num)),
    }
}

fn parse_highlight_args(args: &[String]) -> Vec<(String, Vec<String>)> {
    args.iter()
        .filter_map(|arg| {
            let parts: Vec<&str> = arg.splitn(2, ':').collect();
            if parts.len() == 2 {
                let color = parts[0].to_string();
                let words: Vec<String> =
                    parts[1].split(',').map(|s| s.trim().to_string()).collect();
                Some((color, words))
            } else {
                None
            }
        })
        .collect()
}

fn prompt_collection_interactive(collections: &[SavedQuery]) -> Result<SavedQuery> {
    if collections.is_empty() {
        anyhow::bail!("No collections available for this source");
    }

    let collection = pick("collection", collections, |c| {
        format!("{} [{}]", c.name, collection_query_label(c))
    })?;
    Ok(collection.clone())
}
