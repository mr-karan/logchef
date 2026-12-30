use anyhow::{Context, Result};
use chrono::{DateTime, Duration, TimeZone, Utc};
use clap::Args;
use logchef_core::Config;
use logchef_core::api::{
    AggregationInfo, Client, Column, QueryRequest, QueryStats, SavedQuery, SavedQueryContent,
    SqlQueryRequest,
};
use logchef_core::cache::{
    Cache, Identifier, IdentifierMode, parse_identifier, parse_identifier_with_mode,
    resolve_unique_name,
};
use logchef_core::highlight::{
    FormatOptions, HighlightOptions, Highlighter, format_log_entry_with_options,
};
use logchef_core::timerange::{ResolvedTimeRange, TimeInput, resolve_time_range};
use serde::Serialize;
use url::Url;

use super::documents::{DeleteArgs, Input, Output, Target, document_session};
use crate::cli::{GlobalArgs, OutputVersion};
use crate::commands::{IdentifierFlags, query, resolve_source, resolve_team};
use crate::session;
use crate::ui::{self, WriteAction};

#[derive(Args)]
#[command(after_help = "EXAMPLES:
  # List all saved queries you can see
  logchef saved-queries

  # Inspect or change a saved query. Writes require an API token with saved_queries:write.
  logchef saved-queries get 14 --output json
  logchef saved-queries update 14 --file patch.json

  # Run a saved query by id, name, or an explorer URL
  logchef saved-queries 14
  logchef saved-queries 'Checkout 5xx'
  logchef saved-queries 'https://logs.example.com/logs/explore?team=8&source=11&id=14'")]
pub struct SavedQueriesArgs {
    /// List all saved queries as a global admin, including locked queries
    #[arg(long,conflicts_with_all=["query","team","source","id","name"])]
    all: bool,
    #[command(subcommand)]
    command: Option<Manage>,

    /// Saved-query name, numeric ID, or explorer URL. Lists saved queries if omitted.
    query: Option<String>,

    #[command(flatten)]
    identifier: IdentifierFlags,

    /// Team ID or name. Defaults to the query's resolved team.
    #[arg(long, short = 't')]
    team: Option<String>,

    /// Source ID or name. Defaults to the query's source.
    #[arg(long, short = 'S')]
    source: Option<String>,

    /// Override row limit
    #[arg(long, short = 'l')]
    limit: Option<u32>,

    /// Variable overrides (name=value). Empty clears the default. Repeat for multiselect variables to select multiple values.
    #[arg(long = "var", short = 'V', value_name = "NAME=VALUE")]
    variables: Vec<String>,

    /// Print the query template, resolved variables and their origins, and server-translated query for LogchefQL
    #[arg(long)]
    show_sql: bool,

    /// Output format
    #[arg(long, default_value = "text")]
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

    /// Query timeout in seconds
    #[arg(long, default_value = "30")]
    timeout: u32,
}

#[derive(Clone, Debug, clap::ValueEnum)]
enum OutputFormat {
    Text,
    Json,
    Jsonl,
    JsonFlat,
    Table,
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
    columns: &'a [Column],
    #[serde(skip_serializing_if = "Option::is_none")]
    aggregation: Option<&'a AggregationInfo>,
}

#[derive(Debug)]
struct QuerySelector {
    id: Option<i64>,
    name: Option<String>,
    url_team_id: Option<i64>,
    url_source_id: Option<i64>,
}

#[derive(clap::Subcommand)]
enum Manage {
    /// Inspect a saved query without running it
    Get {
        #[command(flatten)]
        query: Target,
        #[arg(long, default_value = "text")]
        output: Output,
    },
    /// Create from JSON with name, source_id, query_language and a query_content string. Requires an API token with saved_queries:write.
    Create {
        #[command(flatten)]
        input: Input,
        #[arg(long, default_value = "text")]
        output: Output,
    },
    /// Change only the fields in the JSON object. Requires an API token with saved_queries:write.
    Update {
        #[command(flatten)]
        query: Target,
        #[command(flatten)]
        input: Input,
        #[arg(long, default_value = "text")]
        output: Output,
    },
    /// Delete a query and its reports. Requires an API token with saved_queries:write.
    Delete {
        #[command(flatten)]
        query: Target,
        #[command(flatten)]
        delete: DeleteArgs,
        #[arg(long, default_value = "text")]
        output: Output,
    },
}

const EDITABLE: &[&str] = &[
    "name",
    "description",
    "query_language",
    "editor_mode",
    "query_content",
];

async fn query_id(client: &Client, query: Target) -> Result<i64> {
    query
        .resolve("Saved query", client.list_saved_queries(None), |q| {
            (q.id, &q.name)
        })
        .await
}

fn summary(query: SavedQuery) {
    println!(
        "Saved query {}: {} (source {}, {})",
        query.id, query.name, query.source_id, query.query_language
    );
}

async fn manage(command: Manage, s: &session::AuthedSession, global: &GlobalArgs) -> Result<()> {
    let client = &s.client;
    let version = global.output_version;
    match command {
        Manage::Get { query, output } => {
            let id = query_id(client, query).await?;
            output.show(client.get_saved_query(id).await?, summary)
        }
        Manage::Create { input, output } => {
            let fields = [EDITABLE, &["source_id", "created_from_team_id"]].concat();
            let body = input.read("saved query", &fields)?;
            output.write(
                version,
                WriteAction::Created,
                client.create_saved_query(&body).await?,
                None,
                &[],
                summary,
            )
        }
        Manage::Update {
            query,
            input,
            output,
        } => {
            let body = input.read("saved query update", EDITABLE)?;
            let id = query_id(client, query).await?;
            let before = output.before(version, client.get_saved_query(id)).await?;
            output.write(
                version,
                WriteAction::Updated,
                client.update_saved_query(id, &body).await?,
                before,
                EDITABLE,
                summary,
            )
        }
        Manage::Delete {
            query,
            delete,
            output,
        } => {
            let id = query_id(client, query).await?;
            delete
                .run(
                    &format!("saved query {id} and its reports"),
                    client.delete_saved_query(id),
                    output,
                    version,
                )
                .await
        }
    }
}

pub async fn run(args: SavedQueriesArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let write = !matches!(&args.command, None | Some(Manage::Get { .. }));
    let s = document_session(&config, &global, write.then_some("saved_queries:write"))?;
    if args.all {
        if args.command.is_some() {
            return Err(logchef_core::Error::invalid_input("--all is for listing only").into());
        }
        let rows = s.client.admin_saved_queries().await?.raw;
        if matches!(args.output, OutputFormat::Jsonl) {
            if let Some(items) = rows.as_array() {
                for row in items {
                    println!("{row}");
                }
            }
        } else {
            println!("{rows:#}");
        }
        return Ok(());
    }
    if let Some(command) = args.command {
        return manage(command, &s, &global).await;
    }
    let (client, ctx) = (&s.client, &s.ctx);

    let mut cache = Cache::new(&ctx.server_url);

    if args.query.is_none() {
        if args.identifier.id || args.identifier.name {
            return Err(logchef_core::Error::invalid_input(
                "--id and --name require a saved-query identifier",
            )
            .into());
        }
        let source_filter =
            resolve_optional_source_filter(client, &mut cache, ctx, &args, global.output_version)
                .await?;
        let queries = client
            .list_saved_queries(source_filter)
            .await
            .context("Failed to list saved queries")?;
        return list_saved_queries(&queries, &args, global.output_version);
    }

    let selector = parse_query_selector(args.query.as_deref().unwrap(), args.identifier.mode())?;
    let preferred_team_id = resolve_preferred_team(
        client,
        &mut cache,
        ctx,
        &args,
        &selector,
        global.output_version,
    )
    .await?;
    let mut resolved = resolve_query(client, &selector, preferred_team_id).await?;

    let team_id = resolve_execution_team(
        client,
        &mut cache,
        ctx,
        args.team.as_deref(),
        preferred_team_id,
        resolved.resolved_team_id,
        global.output_version,
    )
    .await?;
    let source_id = resolve_execution_source(
        client,
        &mut cache,
        ctx,
        team_id,
        args.source.as_deref(),
        selector.url_source_id,
        resolved.query.source_id,
        global.output_version,
    )
    .await?;

    if source_id != resolved.query.source_id {
        resolved.query.source_id = source_id;
    }

    run_saved_query(
        &config,
        client,
        team_id,
        source_id,
        &resolved.query,
        &args,
        ctx,
        global.quiet,
    )
    .await
}

fn list_saved_queries(
    queries: &[SavedQuery],
    args: &SavedQueriesArgs,
    output_version: OutputVersion,
) -> Result<()> {
    if queries.is_empty() && !output_version.is_v2() {
        println!("No saved queries found.");
        return Ok(());
    }

    match args.output {
        OutputFormat::Json => {
            println!("{}", serde_json::to_string_pretty(queries)?);
        }
        OutputFormat::Jsonl => {
            for q in queries {
                println!("{}", serde_json::to_string(q)?);
            }
        }
        OutputFormat::Msg => {
            anyhow::bail!(
                "--output msg is for running a saved query, not listing. Use --output text|json|jsonl|table."
            );
        }
        OutputFormat::JsonFlat => {
            anyhow::bail!(
                "--output json-flat is for running a saved query, not listing. Use --output json or jsonl."
            );
        }
        OutputFormat::Text | OutputFormat::Table => {
            if queries.is_empty() {
                println!("No saved queries found.");
                return Ok(());
            }
            println!(
                "{:<4} {:<30} {:<12} {:<24} DESCRIPTION",
                "ID", "NAME", "TYPE", "SOURCE"
            );
            println!("{}", "-".repeat(95));
            for q in queries {
                let desc = q.description.as_deref().unwrap_or("");
                println!(
                    "{:<4} {:<30} {:<12} {:<24} {}",
                    q.id,
                    ui::truncate(&q.name, 28),
                    q.query_language,
                    ui::truncate(q.source_name.as_deref().unwrap_or(""), 22),
                    ui::truncate(desc, 28)
                );
            }
            println!("\n{} saved queries", queries.len());
        }
    }

    Ok(())
}

#[allow(clippy::too_many_arguments)]
async fn run_saved_query(
    config: &Config,
    client: &Client,
    team_id: i64,
    source_id: i64,
    query: &SavedQuery,
    args: &SavedQueriesArgs,
    ctx: &logchef_core::config::Context,
    quiet: bool,
) -> Result<()> {
    let content: SavedQueryContent =
        serde_json::from_str(&query.query_content).context("Failed to parse query content")?;

    let variables = content.query_variables(&args.variables)?;
    let final_query = content.content.clone().unwrap_or_default();

    let limit = args.limit.or(content.limit).unwrap_or(ctx.defaults.limit);

    if args.show_sql {
        println!("{}", final_query);
        for variable in &variables {
            if variable.origin == "unset" {
                println!("{} ({}) [unset]", variable.name, variable.var_type);
            } else {
                println!(
                    "{} ({}) = {} [{}]",
                    variable.name, variable.var_type, variable.value, variable.origin
                );
            }
        }
        if query.query_language == "logchefql" {
            let range = saved_query_time_range(&content, ctx.defaults.timezone.as_deref())?;
            let translated = client
                .translate_logchefql(
                    team_id,
                    source_id,
                    &logchef_core::api::TranslateRequest {
                        query: final_query,
                        variables,
                        start_time: Some(range.start),
                        end_time: Some(range.end),
                        timezone: Some(range.timezone),
                        limit: Some(limit),
                        interval: None,
                    },
                )
                .await?;
            if !translated.valid {
                anyhow::bail!("{}", translated.error_message());
            }
            println!("{}", translated.generated_query());
        }
        return Ok(());
    }

    if !quiet {
        eprintln!(
            "Running saved query: {} ({})",
            query.name, query.query_language
        );
    }

    let response = if query.query_language != "logchefql" {
        let (start, end) = parse_time_range(&content, ctx.defaults.timezone.as_deref())?;
        let request = SqlQueryRequest::new(
            final_query,
            variables,
            args.limit,
            Some(args.timeout),
            (start, end),
            ctx.defaults.timezone.as_deref(),
        );
        client
            .query_sql(team_id, source_id, &request)
            .await
            .context("SQL query failed")?
    } else {
        let time_range = saved_query_time_range(&content, ctx.defaults.timezone.as_deref())?;
        let request = QueryRequest {
            variables,
            query: final_query,
            start_time: time_range.start,
            end_time: time_range.end,
            timezone: Some(time_range.timezone),
            limit: Some(limit),
            query_timeout: Some(args.timeout),
            interval: None,
        };
        client
            .query_logchefql(team_id, source_id, &request)
            .await
            .context("Query failed")?
    };

    print_query_response(config, query, args, &response, quiet)
}

fn print_query_response(
    config: &Config,
    _query: &SavedQuery,
    args: &SavedQueriesArgs,
    response: &logchef_core::api::QueryResponse,
    quiet: bool,
) -> Result<()> {
    let entries = response.entries();

    match args.output {
        OutputFormat::Json => {
            let output = JsonOutput {
                logs: entries,
                count: entries.len(),
                stats: &response.stats,
                query_id: response.query_id.as_deref(),
                generated_sql: response.generated_sql.as_deref(),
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
        OutputFormat::Table | OutputFormat::Text if response.aggregation.is_some() => {
            query::print_table(entries, &query::result_columns(response));
            ui::print_stats(
                quiet,
                entries.len(),
                response.stats.execution_time_ms,
                response.stats.rows_read,
            );
        }
        OutputFormat::Table => {
            query::print_table(entries, &query::result_columns(response));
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
                _query.query_language != "logchefql",
            )?;
        }
        OutputFormat::Text => {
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

async fn resolve_query(
    client: &Client,
    selector: &QuerySelector,
    preferred_team_id: Option<i64>,
) -> Result<logchef_core::api::ResolvedSavedQuery> {
    if let Some(id) = selector.id {
        return client
            .resolve_saved_query(id, preferred_team_id)
            .await
            .with_context(|| format!("Failed to resolve saved query {}", id));
    }

    let name = selector
        .name
        .as_ref()
        .ok_or_else(|| anyhow::anyhow!("Saved query selector is empty"))?;
    let queries = client
        .list_saved_queries(None)
        .await
        .context("Failed to list saved queries")?;
    let matches: Vec<_> = queries
        .iter()
        .filter(|q| q.name.eq_ignore_ascii_case(name))
        .collect();

    let id = resolve_unique_name("Saved query", name, &matches, |q| q.id, |q| q.name.clone())?;
    client
        .resolve_saved_query(id, preferred_team_id)
        .await
        .with_context(|| format!("Failed to resolve saved query {}", id))
}

async fn resolve_optional_source_filter(
    client: &Client,
    cache: &mut Cache,
    ctx: &logchef_core::config::Context,
    args: &SavedQueriesArgs,
    output_version: OutputVersion,
) -> Result<Option<i64>> {
    let Some(source) = args.source.as_deref() else {
        return Ok(None);
    };
    if let Identifier::Id(id) = parse_identifier(source) {
        return Ok(Some(id));
    }
    let team_id = resolve_execution_team(
        client,
        cache,
        ctx,
        args.team.as_deref(),
        None,
        0,
        output_version,
    )
    .await?;
    Ok(Some(
        resolve_source(
            client,
            cache,
            team_id,
            Some(source.to_owned()),
            output_version,
        )
        .await?,
    ))
}

async fn resolve_preferred_team(
    client: &Client,
    cache: &mut Cache,
    _ctx: &logchef_core::config::Context,
    args: &SavedQueriesArgs,
    selector: &QuerySelector,
    output_version: OutputVersion,
) -> Result<Option<i64>> {
    if let Some(team) = args.team.as_deref() {
        return Ok(Some(
            resolve_team(client, cache, Some(team.to_owned()), output_version).await?,
        ));
    }
    Ok(selector.url_team_id)
}

async fn resolve_execution_team(
    client: &Client,
    cache: &mut Cache,
    ctx: &logchef_core::config::Context,
    team_arg: Option<&str>,
    preferred_team_id: Option<i64>,
    resolved_team_id: i64,
    output_version: OutputVersion,
) -> Result<i64> {
    if let Some(team) = team_arg {
        return resolve_team(client, cache, Some(team.to_owned()), output_version).await;
    }
    if let Some(id) = preferred_team_id {
        return Ok(id);
    }
    if resolved_team_id != 0 {
        return Ok(resolved_team_id);
    }
    let default_team = ctx.defaults.team_with_env();
    if let Some(team) = default_team.as_deref() {
        return resolve_team(client, cache, Some(team.to_owned()), output_version).await;
    }
    Err(
        logchef_core::Error::invalid_input("Team not specified. Use --team or set defaults.team.")
            .into(),
    )
}

#[allow(clippy::too_many_arguments)]
async fn resolve_execution_source(
    client: &Client,
    cache: &mut Cache,
    ctx: &logchef_core::config::Context,
    team_id: i64,
    source_arg: Option<&str>,
    url_source_id: Option<i64>,
    query_source_id: i64,
    output_version: OutputVersion,
) -> Result<i64> {
    if let Some(source) = source_arg {
        return resolve_source(
            client,
            cache,
            team_id,
            Some(source.to_owned()),
            output_version,
        )
        .await;
    }
    if let Some(id) = url_source_id {
        return Ok(id);
    }
    if query_source_id != 0 {
        return Ok(query_source_id);
    }
    let default_source = ctx.defaults.source_with_env();
    if let Some(source) = default_source.as_deref() {
        return resolve_source(
            client,
            cache,
            team_id,
            Some(source.to_owned()),
            output_version,
        )
        .await;
    }
    Err(logchef_core::Error::invalid_input(
        "Source not specified. Use --source or set defaults.source.",
    )
    .into())
}

fn parse_query_selector(input: &str, mode: IdentifierMode) -> Result<QuerySelector> {
    if mode == IdentifierMode::Auto
        && let Ok(url) = Url::parse(input)
        && url.path().contains("/logs/explore")
    {
        let id = parse_query_param_i64(&url, "id")
            .ok_or_else(|| anyhow::anyhow!("Explorer URL is missing saved-query id parameter"))?;
        return Ok(QuerySelector {
            id: Some(id),
            name: None,
            url_team_id: parse_query_param_i64(&url, "team"),
            url_source_id: parse_query_param_i64(&url, "source"),
        });
    }

    if mode == IdentifierMode::Auto
        && let Ok(id) = input.parse::<i64>()
        && id <= 0
    {
        return Err(logchef_core::Error::invalid_input("Saved query ID must be positive").into());
    }

    match parse_identifier_with_mode(input, mode)? {
        Identifier::Id(id) => {
            if id <= 0 {
                return Err(
                    logchef_core::Error::invalid_input("Saved query ID must be positive").into(),
                );
            }
            Ok(QuerySelector {
                id: Some(id),
                name: None,
                url_team_id: None,
                url_source_id: None,
            })
        }
        Identifier::Name(name) => Ok(QuerySelector {
            id: None,
            name: Some(name),
            url_team_id: None,
            url_source_id: None,
        }),
    }
}

fn parse_query_param_i64(url: &Url, key: &str) -> Option<i64> {
    url.query_pairs()
        .find(|(k, _)| k == key)
        .and_then(|(_, v)| v.parse::<i64>().ok())
}

/// RFC3339 instants and the effective timezone for a saved query.
fn saved_query_time_range(
    content: &SavedQueryContent,
    configured_tz: Option<&str>,
) -> Result<ResolvedTimeRange> {
    let (start, end) = parse_time_range(content, configured_tz)?;
    Ok(resolve_time_range(
        TimeInput::Rfc3339 { start, end },
        configured_tz,
    ))
}

fn parse_time_range(
    content: &SavedQueryContent,
    configured_tz: Option<&str>,
) -> Result<(DateTime<Utc>, DateTime<Utc>)> {
    if let Some(tr) = &content.time_range {
        if let Some(rel) = &tr.relative {
            let end = Utc::now();
            return logchef_core::timerange::calendar_range(rel, end, configured_tz)
                .map(|result| result.map_err(anyhow::Error::from))
                .unwrap_or_else(|| Ok((end - parse_duration(rel)?, end)));
        }

        if let Some(abs) = &tr.absolute {
            let start = Utc
                .timestamp_millis_opt(abs.start)
                .single()
                .ok_or_else(|| anyhow::anyhow!("Invalid start timestamp"))?;
            let end = Utc
                .timestamp_millis_opt(abs.end)
                .single()
                .ok_or_else(|| anyhow::anyhow!("Invalid end timestamp"))?;
            return Ok((start, end));
        }
    }

    let end = Utc::now();
    Ok((end - Duration::minutes(15), end))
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

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn saved_query_window_preserves_instants_with_the_effective_zone() {
        let start = Utc.with_ymd_and_hms(2026, 7, 14, 3, 30, 0).unwrap();
        let end = Utc.with_ymd_and_hms(2026, 7, 14, 4, 0, 0).unwrap();
        let content: SavedQueryContent = serde_json::from_value(serde_json::json!({
            "timeRange": { "absolute": {
                "start": start.timestamp_millis(),
                "end": end.timestamp_millis(),
            }}
        }))
        .unwrap();

        let range = saved_query_time_range(&content, Some("Asia/Kolkata")).unwrap();
        assert_eq!(range.start, "2026-07-14T03:30:00Z");
        assert_eq!(range.end, "2026-07-14T04:00:00Z");
        assert_eq!(range.timezone, "Asia/Kolkata");
    }

    #[test]
    fn saved_query_relative_window_spans_the_requested_duration() {
        let content: SavedQueryContent = serde_json::from_value(serde_json::json!({
            "timeRange": { "relative": "1h" }
        }))
        .unwrap();
        let range = saved_query_time_range(&content, Some("Asia/Kolkata")).unwrap();
        assert_eq!(range.timezone, "Asia/Kolkata");
        let wall = |s: &str| DateTime::parse_from_rfc3339(s).unwrap().with_timezone(&Utc);
        let end = wall(&range.end);
        assert!(
            (Utc::now() - end).num_seconds().abs() < 5,
            "end is now, read in Asia/Kolkata"
        );
        assert_eq!(end - wall(&range.start), Duration::hours(1));
    }

    #[test]
    fn parses_explorer_url_selector() {
        let selector = parse_query_selector(
            "https://logs.example.com/logs/explore?team=8&source=11&id=14",
            IdentifierMode::Auto,
        )
        .unwrap();
        assert_eq!(selector.id, Some(14));
        assert_eq!(selector.url_team_id, Some(8));
        assert_eq!(selector.url_source_id, Some(11));
    }

    #[test]
    fn parses_numeric_selector() {
        let selector = parse_query_selector("42", IdentifierMode::Auto).unwrap();
        assert_eq!(selector.id, Some(42));
        assert!(selector.name.is_none());

        let forced_id = parse_query_selector("42", IdentifierMode::Id).unwrap();
        assert_eq!(forced_id.id, Some(42));
        assert!(parse_query_selector("not-a-number", IdentifierMode::Id).is_err());
    }

    #[test]
    fn parses_name_selector() {
        let selector = parse_query_selector("Error Dashboard", IdentifierMode::Auto).unwrap();
        assert_eq!(selector.name.as_deref(), Some("Error Dashboard"));

        let numeric_name = parse_query_selector("404", IdentifierMode::Name).unwrap();
        assert_eq!(numeric_name.id, None);
        assert_eq!(numeric_name.name.as_deref(), Some("404"));
    }
}
