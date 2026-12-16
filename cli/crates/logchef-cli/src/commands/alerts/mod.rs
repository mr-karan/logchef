mod render;

use anyhow::{Context, Result, bail};
use chrono::{DateTime, SecondsFormat, Utc};
use clap::{Args, Subcommand};
use logchef_core::Config;
use logchef_core::api::{Alert, AlertDryRun, BacktestResult};
use logchef_core::cache::{
    Cache, Identifier, IdentifierMode, parse_identifier_with_mode, resolve_unique_name,
};
use logchef_core::timerange::resolve_timezone;
use std::collections::BTreeMap;

use crate::cli::{GlobalArgs, OutputVersion};
use crate::commands::sql::wall_clock_to_utc;
use crate::commands::{
    IdentifierFlags, changes_to_json, confirm_delete, diff_json_fields, read_json_object,
    resolve_source_id, sanitize_for_prompt,
};
use crate::session;
use crate::ui;

use render::{
    RuleShape, duration, percent, render_alert_detail, render_alerts, render_backtest,
    render_history, render_instances, render_test, yes_no,
};

/// The server stops a backtest after 60 seconds; the request outlives it.
const BACKTEST_TIMEOUT_SECS: u64 = 75;

/// The shortest and longest range the server replays.
const BACKTEST_MIN_RANGE_SECS: i64 = 3600;
const BACKTEST_MAX_RANGE_SECS: i64 = 7 * 24 * 3600;

/// Writable fields of `UpdateAlertRequest` (`pkg/models/alerts.go`).
/// `CreateAlertRequest` adds `source_id`.
const UPDATE_WRITABLE_KEYS: &[&str] = &[
    "annotations",
    "condition_json",
    "description",
    "destination_ids",
    "editor_mode",
    "frequency_seconds",
    "generator_url",
    "group_by",
    "is_active",
    "labels",
    "lookback_seconds",
    "name",
    "no_data_policy",
    "notify_on_resolve",
    "query",
    "query_language",
    "severity",
    "threshold_operator",
    "threshold_value",
];

/// Read-only fields returned by `GET /api/v1/alerts/:id`, dropped on `update`
/// so a file saved from `alerts get --output json` works directly.
const READ_ONLY_ALERT_KEYS: &[&str] = &[
    "created_at",
    "created_by",
    "id",
    "instance_counts",
    "last_evaluated_at",
    "last_state",
    "last_triggered_at",
    "updated_at",
];

/// Fields forwarded to `POST /api/v1/alerts/test` during `--dry-run`.
const TEST_QUERY_KEYS: &[&str] = &[
    "source_id",
    "query_language",
    "editor_mode",
    "query",
    "condition_json",
    "lookback_seconds",
    "threshold_operator",
    "threshold_value",
    "group_by",
    "no_data_policy",
];

#[derive(Args)]
#[command(after_help = "EXAMPLES:
  # List rules of every source or of one, or inspect one rule by ID
  logchef alerts list
  logchef alerts list -t platform -S app-logs
  logchef alerts get 4

  # Evaluate or replay an unsaved rule
  logchef alerts test -f rule.json -S app-logs
  cat rule.json | logchef alerts backtest -f - --range 24h --frequency 300
  logchef alerts backtest -f rule.json --from '2026-11-24 09:00:00' --to '2026-11-24 15:00:00'

  # Dry-run, create (paused by default when is_active is absent), then resume
  logchef alerts create -f rule.json -S app-logs --dry-run
  logchef alerts create -f rule.json -S app-logs
  logchef alerts resume 4

  # Patch a rule, inspect history/instances, pause, resolve, or delete
  logchef alerts update 4 -f patch.json --dry-run
  logchef alerts update 4 -f patch.json
  logchef alerts history 4 --limit 20
  logchef alerts instances 4
  logchef alerts pause 4
  logchef alerts resolve 4 --group-key '[\"api\"]' --message 'fixed in deploy'
  logchef alerts delete 4 --yes

A rule file holds the JSON body of POST /api/v1/alerts (or POST /api/v1/alerts/test
for test/backtest). A missing source_id comes from -S (or the default source).
Creating or updating inside-only rules (create, update, pause, resume) works with
either an API token holding alerts:write (--token or LOGCHEF_AUTH_TOKEN) or a
temporary OAuth write grant (`logchef auth --allow-writes alerts`). Attaching
outside destinations, deleting, and resolving rules require an API token with
alerts:write. Read commands (list, get, test, backtest, history, instances) work
with a standard read-only `logchef auth` sign-in. Creating a rule without
is_active creates it paused.")]
pub struct AlertsArgs {
    #[command(subcommand)]
    command: AlertsCommand,
}

impl AlertsArgs {
    pub fn is_dry_run(&self) -> bool {
        matches!(
            self.command,
            AlertsCommand::Create(CreateArgs { dry_run: true, .. })
                | AlertsCommand::Update(UpdateArgs { dry_run: true, .. })
        )
    }
}

#[derive(Subcommand)]
enum AlertsCommand {
    /// List alert rules, of one source or of every source you can see.
    List(ListArgs),
    /// Show one alert rule by ID.
    Get(GetArgs),
    /// Create an alert rule from a JSON file or stdin.
    Create(CreateArgs),
    /// Patch an alert rule by ID from a JSON file or stdin.
    Update(UpdateArgs),
    /// Delete an alert rule by ID.
    Delete(DeleteArgs),
    /// Pause an alert rule. Stops evaluation; groups that are already firing
    /// stay open with no resolved notice (use `logchef alerts resolve` to
    /// close them).
    Pause(IdArgs),
    /// Resume a paused alert rule.
    Resume(IdArgs),
    /// Manually resolve a firing alert rule or one of its groups.
    Resolve(ResolveArgs),
    /// Show recent trigger and resolution history for an alert rule.
    History(HistoryArgs),
    /// List a rule's group instances, firing first.
    Instances(IdArgs),
    /// Evaluate an unsaved rule once and show the value and samples.
    Test(TestArgs),
    /// Replay an unsaved rule over a past range and show what it would have
    /// sent.
    Backtest(BacktestArgs),
}

#[derive(Args)]
struct SourceArgs {
    /// Team ID or name, to find a source by name
    #[arg(long, short = 't')]
    team: Option<String>,

    /// Source ID or name
    #[arg(long, short = 'S')]
    source: Option<String>,
}

#[derive(Args)]
struct ListArgs {
    #[command(flatten)]
    scope: SourceArgs,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Args)]
struct GetArgs {
    /// Alert rule ID or exact name
    #[arg(value_name = "ID_OR_NAME")]
    alert: String,

    #[command(flatten)]
    identifier: IdentifierFlags,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Args)]
struct IdArgs {
    /// Alert rule ID or exact name
    #[arg(value_name = "ID_OR_NAME")]
    alert: String,

    #[command(flatten)]
    identifier: IdentifierFlags,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Args)]
struct CreateArgs {
    #[command(flatten)]
    scope: SourceArgs,

    /// JSON request body, a file path or - for stdin
    #[arg(long, short = 'f')]
    file: String,

    /// Preview via the server (/alerts/preview) and run alerts/test without saving
    #[arg(long)]
    dry_run: bool,

    /// Exit 0 and keep the existing rule if one with the same name exists on the source
    #[arg(long, conflicts_with = "allow_duplicate")]
    if_not_exists: bool,

    /// Create the rule even if another rule on the source has the same name
    #[arg(long, conflicts_with = "if_not_exists")]
    allow_duplicate: bool,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Args)]
struct UpdateArgs {
    /// Alert rule ID or exact name
    #[arg(value_name = "ID_OR_NAME")]
    alert: String,

    #[command(flatten)]
    identifier: IdentifierFlags,

    /// JSON patch body, a file path or - for stdin
    #[arg(long, short = 'f')]
    file: String,

    /// Preview changes via the server (/alerts/:id/preview) and run alerts/test without saving
    #[arg(long)]
    dry_run: bool,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Args)]
struct DeleteArgs {
    /// Alert rule ID or exact name
    #[arg(value_name = "ID_OR_NAME")]
    alert: String,

    #[command(flatten)]
    identifier: IdentifierFlags,

    /// Skip the confirmation prompt
    #[arg(long)]
    yes: bool,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Args)]
struct ResolveArgs {
    /// Alert rule ID or exact name
    #[arg(value_name = "ID_OR_NAME")]
    alert: String,

    #[command(flatten)]
    identifier: IdentifierFlags,

    /// Resolve one group by its group_key, e.g. '["api"]' (copy from `alerts instances <id> --output json`; omit for every group)
    #[arg(long)]
    group_key: Option<String>,

    /// Optional resolution note
    #[arg(long)]
    message: Option<String>,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Args)]
struct HistoryArgs {
    /// Alert rule ID or exact name
    #[arg(value_name = "ID_OR_NAME")]
    alert: String,

    #[command(flatten)]
    identifier: IdentifierFlags,

    /// Maximum number of history entries (server caps at alerts.history_limit)
    #[arg(long)]
    limit: Option<u32>,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Args)]
struct TestArgs {
    #[command(flatten)]
    scope: SourceArgs,

    /// JSON request body, a file path or - for stdin
    #[arg(long, short = 'f')]
    file: String,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Args)]
struct BacktestArgs {
    #[command(flatten)]
    test: TestArgs,

    /// The past range to replay; sets range_seconds
    #[arg(long, conflicts_with = "from")]
    range: Option<Range>,

    /// When the replayed range ends (default now); sets end_time.
    /// YYYY-MM-DD HH:MM:SS is wall-clock in the effective timezone; an
    /// RFC3339 instant needs none.
    #[arg(long, conflicts_with = "from")]
    end: Option<String>,

    /// Start of the window to replay, in the same forms as --end. With --to,
    /// sets end_time and range_seconds (1h to 7d).
    #[arg(long, requires = "to")]
    from: Option<String>,

    /// End of the window to replay, in the same forms as --end.
    #[arg(long, requires = "from")]
    to: Option<String>,

    /// Seconds between evaluations; sets frequency_seconds
    #[arg(long)]
    frequency: Option<u32>,
}

#[derive(Clone, Copy, Debug, clap::ValueEnum)]
enum Range {
    #[value(name = "1h")]
    Hour,
    #[value(name = "6h")]
    SixHours,
    #[value(name = "24h")]
    Day,
    #[value(name = "7d")]
    Week,
}

impl Range {
    fn seconds(self) -> u32 {
        match self {
            Range::Hour => 3600,
            Range::SixHours => 6 * 3600,
            Range::Day => 24 * 3600,
            Range::Week => 7 * 24 * 3600,
        }
    }
}

#[derive(Clone, Copy, Debug, clap::ValueEnum)]
enum OutputFormat {
    Text,
    Json,
}

pub async fn run(args: AlertsArgs, global: GlobalArgs) -> Result<()> {
    match args.command {
        AlertsCommand::List(args) => list(args, global).await,
        AlertsCommand::Get(args) => get(args, global).await,
        AlertsCommand::Create(args) => create(args, global).await,
        AlertsCommand::Update(args) => update(args, global).await,
        AlertsCommand::Delete(args) => delete(args, global).await,
        AlertsCommand::Pause(args) => set_active(args, global, false).await,
        AlertsCommand::Resume(args) => set_active(args, global, true).await,
        AlertsCommand::Resolve(args) => resolve(args, global).await,
        AlertsCommand::History(args) => history(args, global).await,
        AlertsCommand::Instances(args) => instances(args, global).await,
        AlertsCommand::Test(args) => test(args, global).await,
        AlertsCommand::Backtest(args) => backtest(args, global).await,
    }
}

async fn list(args: ListArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let source = args
        .scope
        .source
        .or_else(|| s.ctx.defaults.source_with_env());
    let source_id = match source {
        Some(source) => {
            let team = args.scope.team.or_else(|| s.ctx.defaults.team_with_env());
            let mut cache = Cache::new(&s.ctx.server_url);
            Some(
                resolve_source_id(&s.client, &mut cache, team, source, global.output_version)
                    .await?,
            )
        }
        None => None,
    };
    let alerts = s
        .client
        .list_alerts(source_id)
        .await
        .map_err(|err| explain_alert_error(err, "list alert rules", None, None))?;
    match args.output {
        OutputFormat::Json => println!("{}", serde_json::to_string_pretty(&alerts.raw)?),
        OutputFormat::Text => print!("{}", render_alerts(&alerts.parse()?)),
    }
    Ok(())
}

async fn resolve_alert_id(
    client: &logchef_core::api::Client,
    input: &str,
    mode: IdentifierMode,
) -> Result<i64> {
    match parse_identifier_with_mode(input, mode)? {
        Identifier::Id(id) => {
            if id <= 0 {
                return Err(logchef_core::Error::invalid_input(format!(
                    "Alert rule ID must be positive, got {id}"
                ))
                .into());
            }
            Ok(id)
        }
        Identifier::Name(name) => {
            let alerts = client
                .list_alerts(None)
                .await
                .map_err(|err| explain_alert_error(err, "list alert rules", None, None))?;
            let parsed = alerts.parse()?;
            let mut matches: Vec<&Alert> = parsed.iter().filter(|a| a.name == name).collect();
            if matches.is_empty() {
                matches = parsed
                    .iter()
                    .filter(|a| a.name.eq_ignore_ascii_case(&name))
                    .collect();
            }
            Ok(resolve_unique_name(
                "Alert rule",
                &name,
                &matches,
                |a| a.id,
                |a| a.name.clone(),
            )?)
        }
    }
}

async fn get(args: GetArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let alert_id = resolve_alert_id(&s.client, &args.alert, args.identifier.mode()).await?;
    let alert = s
        .client
        .get_alert(alert_id)
        .await
        .map_err(|err| explain_alert_error(err, "get alert rule", Some(alert_id), None))?;
    match args.output {
        OutputFormat::Json => println!("{}", serde_json::to_string_pretty(&alert.raw)?),
        OutputFormat::Text => {
            let zone = resolve_timezone(s.ctx.defaults.timezone.as_deref());
            print!("{}", render_alert_detail(&alert.parse()?, &zone));
        }
    }
    Ok(())
}

async fn create(args: CreateArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let raw = read_json_object(&args.file, "POST /api/v1/alerts")?;
    let mut request = prepare_create_body(raw, &args.file)?;
    fill_source_id(
        &mut request,
        &args.scope,
        &s,
        !args.dry_run,
        global.output_version,
    )
    .await?;
    let source_id = request["source_id"]
        .as_i64()
        .filter(|id| *id > 0)
        .ok_or_else(|| {
            logchef_core::Error::invalid_input(format!(
                "source_id in '{}' must be a positive integer",
                args.file
            ))
        })?;

    if args.dry_run {
        require_alert_dry_run_capability(&s.client).await?;
    }

    if !args.allow_duplicate
        && let Some(name) = request.get("name").and_then(|v| v.as_str())
    {
        let existing = s
            .client
            .list_alerts(Some(source_id))
            .await
            .map_err(|err| explain_alert_error(err, "list alert rules", None, None))?;
        let parsed = existing.parse()?;
        if let Some((dup, dup_raw)) = find_duplicate_alert(&parsed, &existing.raw, name) {
            if args.if_not_exists {
                match args.output {
                    OutputFormat::Json => {
                        ui::print_write(
                            global.output_version,
                            action_json("exists", Some(dup.id), false, Some(dup_raw.clone())),
                            ui::WriteEnvelope::new(ui::WriteAction::Unchanged, false, dup_raw),
                        )?;
                    }
                    OutputFormat::Text => {
                        println!(
                            "Alert rule {} \"{}\" already exists on source {}. Nothing was saved.",
                            dup.id, dup.name, dup.source_id
                        );
                    }
                }
                return Ok(());
            }
            let file_hint = if args.file == "-" {
                "<file>"
            } else {
                args.file.as_str()
            };
            bail!(
                "A rule named \"{}\" already exists on source {} (id {}). Update it with \
                 `logchef alerts update {} -f {}`, or pass --if-not-exists to keep it, or \
                 --allow-duplicate to create a second one.",
                dup.name,
                source_id,
                dup.id,
                dup.id,
                file_hint
            );
        }
    }

    if args.dry_run {
        let preview = s
            .client
            .create_alert_dry_run(&request)
            .await
            .map_err(|err| explain_preview_error(err, None, None))?;
        return run_dry_run(
            &s.client,
            preview,
            DryRunContext {
                alert_id: None,
                touched_test_fields: true,
                changes: None,
                timezone: s.ctx.defaults.timezone.as_deref(),
                quiet: global.quiet,
                output_version: global.output_version,
            },
            args.output,
        )
        .await;
    }

    let created = s
        .client
        .create_alert(&request)
        .await
        .map_err(|err| explain_alert_error(err, "create alert rule", None, None))?;
    let parsed = created.parse()?;
    match args.output {
        OutputFormat::Json => {
            ui::print_write(
                global.output_version,
                action_json("created", Some(parsed.id), true, Some(created.raw.clone())),
                ui::WriteEnvelope::new(ui::WriteAction::Created, false, created.raw),
            )?;
        }
        OutputFormat::Text => {
            if parsed.is_active {
                println!(
                    "Created alert rule {} \"{}\" on source {}. Active: yes.",
                    parsed.id, parsed.name, parsed.source_id
                );
            } else {
                println!(
                    "Created alert rule {} \"{}\" on source {}. Active: no. Resume with `logchef alerts resume {}`.",
                    parsed.id, parsed.name, parsed.source_id, parsed.id
                );
            }
        }
    }
    Ok(())
}

async fn update(args: UpdateArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let alert_id = resolve_alert_id(&s.client, &args.alert, args.identifier.mode()).await?;
    let raw = read_json_object(&args.file, "PUT /api/v1/alerts/:id")?;
    let (patch, file_source_id) = prepare_update_patch(raw, &args.file)?;

    if patch.is_empty() && file_source_id.is_none() {
        return Err(logchef_core::Error::invalid_input(format!(
            "The patch in '{}' has no updatable fields.",
            args.file
        ))
        .into());
    }

    if args.dry_run {
        require_alert_dry_run_capability(&s.client).await?;
        let existing = s
            .client
            .get_alert(alert_id)
            .await
            .map_err(|err| explain_alert_error(err, "get alert rule", Some(alert_id), None))?;
        let existing_alert = existing.parse()?;
        check_update_source_id(alert_id, existing_alert.source_id, file_source_id)?;
        if patch.is_empty() {
            return Err(logchef_core::Error::invalid_input(format!(
                "The patch in '{}' has no updatable fields.",
                args.file
            ))
            .into());
        }

        let touched_test_fields = patch
            .iter()
            .any(|(k, v)| !v.is_null() && TEST_QUERY_KEYS.contains(&k.as_str()));
        let preview = s
            .client
            .update_alert_dry_run(alert_id, &serde_json::Value::Object(patch))
            .await
            .map_err(|err| explain_preview_error(err, Some(alert_id), Some("edit")))?;
        let changes = diff_json_fields(&existing.raw, &preview.alert, UPDATE_WRITABLE_KEYS);
        return run_dry_run(
            &s.client,
            preview,
            DryRunContext {
                alert_id: Some(alert_id),
                touched_test_fields,
                changes: Some(changes),
                timezone: s.ctx.defaults.timezone.as_deref(),
                quiet: global.quiet,
                output_version: global.output_version,
            },
            args.output,
        )
        .await;
    }

    let before = if let Some(sid) = file_source_id {
        let existing = s
            .client
            .get_alert(alert_id)
            .await
            .map_err(|err| explain_alert_error(err, "get alert rule", Some(alert_id), None))?;
        let existing_alert = existing.parse()?;
        check_update_source_id(alert_id, existing_alert.source_id, Some(sid))?;
        Some(existing.raw)
    } else if global.output_version.is_v2() && matches!(args.output, OutputFormat::Json) {
        s.client.get_alert(alert_id).await.ok().map(|a| a.raw)
    } else {
        None
    };

    if patch.is_empty() {
        return Err(logchef_core::Error::invalid_input(format!(
            "The patch in '{}' has no updatable fields.",
            args.file
        ))
        .into());
    }

    let updated = s
        .client
        .update_alert(alert_id, &serde_json::Value::Object(patch))
        .await
        .map_err(|err| {
            explain_alert_error(err, "update alert rule", Some(alert_id), Some("edit"))
        })?;
    let parsed = updated.parse()?;
    match args.output {
        OutputFormat::Json => {
            let (v2_action, v2_changes) = diff_update_envelope(before.as_ref(), &updated.raw);
            ui::print_write(
                global.output_version,
                action_json("updated", Some(parsed.id), true, Some(updated.raw.clone())),
                ui::WriteEnvelope::new(v2_action, false, updated.raw).with_changes(v2_changes),
            )?;
        }
        OutputFormat::Text => {
            println!(
                "Updated alert rule {} \"{}\" on source {}. Active: {}.",
                parsed.id,
                parsed.name,
                parsed.source_id,
                yes_no(parsed.is_active)
            );
        }
    }
    Ok(())
}

const TOO_OLD_FOR_DRY_RUN: &str = "This server is too old for --dry-run (missing \
    capabilities.alert_dry_run in /api/v1/meta); run without --dry-run or upgrade the server.";

struct DryRunContext<'a> {
    alert_id: Option<i64>,
    touched_test_fields: bool,
    changes: Option<BTreeMap<String, (serde_json::Value, serde_json::Value)>>,
    timezone: Option<&'a str>,
    quiet: bool,
    output_version: OutputVersion,
}

async fn require_alert_dry_run_capability(client: &logchef_core::api::Client) -> Result<()> {
    let meta = client
        .get_meta()
        .await
        .map_err(|err| anyhow::Error::new(err).context("Failed to check server capabilities"))?;
    if !meta.data.capabilities.alert_dry_run {
        bail!("{TOO_OLD_FOR_DRY_RUN}");
    }
    Ok(())
}

/// Maps a 404/405 from a preview route on an older replica (for example during
/// a rolling upgrade) to the "too old" error, while keeping a server JSON
/// alert-not-found 404 intact.
fn explain_preview_error(
    err: logchef_core::Error,
    alert_id: Option<i64>,
    creator_verb: Option<&str>,
) -> anyhow::Error {
    match &err {
        logchef_core::Error::Api {
            status: Some(status @ 405),
            ..
        } => anyhow::Error::new(ui::PlainApiError::new(
            Some(*status),
            TOO_OLD_FOR_DRY_RUN,
            Some("unsupported_server".to_owned()),
        )),
        // An older server has no preview route: its catch-all answers
        // `API route not found` (or a bare 404 from a proxy). Only the
        // preview handler's own `Alert not found` means the rule is missing.
        logchef_core::Error::Api {
            status: Some(status @ 404),
            message,
            ..
        } if !message.eq_ignore_ascii_case("Alert not found") => {
            anyhow::Error::new(ui::PlainApiError::new(
                Some(*status),
                TOO_OLD_FOR_DRY_RUN,
                Some("unsupported_server".to_owned()),
            ))
        }
        _ => explain_alert_error(err, "preview alert rule", alert_id, creator_verb),
    }
}

/// Shared preview runner for `alerts create --dry-run` and `alerts update --dry-run`.
/// Saves no rule, destination link, episode change, notification, audit event, or
/// local cache. An API token's last_used_at or an expired OAuth sign-in's refresh
/// token may still update as auth housekeeping.
async fn run_dry_run(
    client: &logchef_core::api::Client,
    preview: AlertDryRun,
    ctx: DryRunContext<'_>,
    output: OutputFormat,
) -> Result<()> {
    if preview.group_by_changed && !ctx.quiet {
        eprintln!(
            "Warning: changing group_by closes open firing episodes on save and sends resolved notifications."
        );
    }
    let test_req = build_test_request(&preview.alert);
    let test_outcome = match client.test_alert(&test_req).await {
        Ok(result) => {
            let parsed = result.parse()?;
            if !ctx.quiet {
                for warning in &parsed.warnings {
                    eprintln!("Warning: {warning}");
                }
            }
            Some((parsed, result.raw))
        }
        Err(logchef_core::Error::Api {
            status: Some(400 | 422),
            message,
            ..
        }) if !ctx.touched_test_fields => {
            if !ctx.quiet {
                eprintln!("Warning: skipped test evaluation: {message}");
            }
            None
        }
        Err(err) => {
            return Err(explain_alert_error(
                err,
                "test the alert rule",
                ctx.alert_id,
                None,
            ));
        }
    };
    match output {
        OutputFormat::Json => {
            let v1_changes = ctx.changes.as_ref().map(changes_to_json);
            let v2_changes = ctx
                .changes
                .as_ref()
                .filter(|m| !m.is_empty())
                .map(changes_to_json);
            let v2_preview = test_outcome.map(|(_, raw)| raw);
            let v1_test = v2_preview.clone().unwrap_or(serde_json::Value::Null);
            let v2_action = match ctx.alert_id {
                None => ui::WriteAction::Created,
                Some(_) if v2_changes.is_none() => ui::WriteAction::Unchanged,
                Some(_) => ui::WriteAction::Updated,
            };
            let mut v2_data = preview.alert.clone();
            if let Some(obj) = v2_data.as_object_mut() {
                if let Some(id) = ctx.alert_id {
                    obj.entry("id".to_owned()).or_insert_with(|| id.into());
                }
                obj.insert(
                    "group_by_changed".to_owned(),
                    preview.group_by_changed.into(),
                );
            }
            ui::print_write(
                ctx.output_version,
                dry_run_json(ctx.alert_id, preview.alert, v1_changes, v1_test),
                ui::WriteEnvelope::new(v2_action, true, v2_data)
                    .with_changes(v2_changes)
                    .with_preview(v2_preview),
            )?;
        }
        OutputFormat::Text => {
            if ctx.changes.is_none()
                && let Ok(would_be) = serde_json::from_value::<Alert>(preview.alert)
            {
                let zone = resolve_timezone(ctx.timezone);
                println!("{}", render_alert_detail(&would_be, &zone));
            }
            if let Some((parsed, _)) = test_outcome {
                print!("{}", render_test(&parsed));
            }
            if let Some(changes) = ctx.changes {
                if changes.is_empty() {
                    println!("\nChanges: none");
                } else {
                    println!("\nChanges:");
                    for (key, (from, to)) in &changes {
                        println!("  {key}: {from} -> {to}");
                    }
                }
            }
            println!("Dry run: nothing was saved.");
        }
    }
    Ok(())
}

async fn delete(args: DeleteArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let alert_id = resolve_alert_id(&s.client, &args.alert, args.identifier.mode()).await?;
    let existing = s
        .client
        .get_alert(alert_id)
        .await
        .map_err(|err| explain_alert_error(err, "get alert rule", Some(alert_id), None))?;
    let alert = existing.parse()?;

    confirm_delete(
        args.yes,
        &format!("alert rule {}", alert_id),
        &format!(
            "Delete alert rule {} \"{}\" on source {}? [y/N] ",
            alert.id,
            sanitize_for_prompt(&alert.name),
            alert.source_id
        ),
    )?;

    s.client.delete_alert(alert_id).await.map_err(|err| {
        explain_alert_error(err, "delete alert rule", Some(alert_id), Some("delete"))
    })?;

    match args.output {
        OutputFormat::Json => {
            ui::print_write(
                global.output_version,
                action_json("deleted", Some(alert.id), true, None),
                ui::WriteEnvelope::new(ui::WriteAction::Deleted, false, existing.raw),
            )?;
        }
        OutputFormat::Text => {
            println!(
                "Deleted alert rule {} \"{}\" on source {}.",
                alert.id, alert.name, alert.source_id
            );
        }
    }
    Ok(())
}

async fn set_active(args: IdArgs, global: GlobalArgs, active: bool) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let alert_id = resolve_alert_id(&s.client, &args.alert, args.identifier.mode()).await?;
    let before = if global.output_version.is_v2() && matches!(args.output, OutputFormat::Json) {
        s.client.get_alert(alert_id).await.ok().map(|a| a.raw)
    } else {
        None
    };
    let verb = if active { "resume" } else { "pause" };
    let updated = s
        .client
        .update_alert(alert_id, &serde_json::json!({"is_active": active}))
        .await
        .map_err(|err| {
            explain_alert_error(
                err,
                &format!("{verb} alert rule"),
                Some(alert_id),
                Some("edit"),
            )
        })?;
    let parsed = updated.parse()?;
    let action = if active { "resumed" } else { "paused" };
    let label = if active { "Resumed" } else { "Paused" };
    match args.output {
        OutputFormat::Json => {
            let (v2_action, v2_changes) = diff_update_envelope(before.as_ref(), &updated.raw);
            ui::print_write(
                global.output_version,
                action_json(action, Some(parsed.id), true, Some(updated.raw.clone())),
                ui::WriteEnvelope::new(v2_action, false, updated.raw).with_changes(v2_changes),
            )?;
        }
        OutputFormat::Text => {
            println!(
                "{label} alert rule {} \"{}\" on source {}.",
                parsed.id, parsed.name, parsed.source_id
            );
        }
    }
    Ok(())
}

async fn resolve(args: ResolveArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let alert_id = resolve_alert_id(&s.client, &args.alert, args.identifier.mode()).await?;
    let mut body = serde_json::Map::new();
    if let Some(message) = args.message {
        body.insert("message".to_owned(), message.into());
    }
    if let Some(group_key) = &args.group_key {
        body.insert("group_key".to_owned(), group_key.clone().into());
    }
    s.client
        .resolve_alert(alert_id, &serde_json::Value::Object(body))
        .await
        .map_err(|err| match err {
            logchef_core::Error::Api {
                status: Some(404),
                ref message,
                error_type,
                ..
            } if message == "Alert is not active" => anyhow::Error::new(ui::PlainApiError::new(
                Some(404),
                format!("Rule {} has nothing firing to resolve.", alert_id),
                error_type,
            )),
            other => {
                explain_alert_error(other, "resolve alert rule", Some(alert_id), Some("resolve"))
            }
        })?;

    match args.output {
        OutputFormat::Json => {
            let v2_data = if global.output_version.is_v2() {
                let mut data = s
                    .client
                    .get_alert(alert_id)
                    .await
                    .ok()
                    .map(|a| a.raw)
                    .unwrap_or_else(|| serde_json::json!({"id": alert_id}));
                if let Some(group_key) = &args.group_key
                    && let Some(obj) = data.as_object_mut()
                {
                    obj.insert("group_key".to_owned(), group_key.clone().into());
                }
                data
            } else {
                serde_json::Value::Null
            };
            ui::print_write(
                global.output_version,
                action_json("resolved", Some(alert_id), true, None),
                ui::WriteEnvelope::new(ui::WriteAction::Updated, false, v2_data),
            )?;
        }
        OutputFormat::Text => match args.group_key {
            Some(group_key) => println!("Resolved alert rule {} (group {group_key}).", alert_id),
            None => println!("Resolved alert rule {}.", alert_id),
        },
    }
    Ok(())
}

async fn history(args: HistoryArgs, global: GlobalArgs) -> Result<()> {
    if args.limit == Some(0) {
        return Err(logchef_core::Error::invalid_input("--limit must be greater than zero").into());
    }
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let alert_id = resolve_alert_id(&s.client, &args.alert, args.identifier.mode()).await?;
    let history = s
        .client
        .list_alert_history(alert_id, args.limit)
        .await
        .map_err(|err| explain_alert_error(err, "read alert history", Some(alert_id), None))?;
    match args.output {
        OutputFormat::Json => println!("{}", serde_json::to_string_pretty(&history.raw)?),
        OutputFormat::Text => {
            let zone = resolve_timezone(s.ctx.defaults.timezone.as_deref());
            print!("{}", render_history(&history.parse()?, &zone));
        }
    }
    Ok(())
}

async fn instances(args: IdArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let alert_id = resolve_alert_id(&s.client, &args.alert, args.identifier.mode()).await?;
    let instances = s
        .client
        .list_alert_instances(alert_id)
        .await
        .map_err(|err| explain_alert_error(err, "list alert instances", Some(alert_id), None))?;
    match args.output {
        OutputFormat::Json => println!("{}", serde_json::to_string_pretty(&instances.raw)?),
        OutputFormat::Text => {
            let zone = resolve_timezone(s.ctx.defaults.timezone.as_deref());
            print!("{}", render_instances(&instances.parse()?, &zone));
        }
    }
    Ok(())
}

async fn test(args: TestArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let request = read_request(&args, &s, global.output_version).await?;
    let result = s
        .client
        .test_alert(&request)
        .await
        .map_err(|err| explain_alert_error(err, "test the alert rule", None, None))?;
    match args.output {
        OutputFormat::Json => println!("{}", serde_json::to_string_pretty(&result.raw)?),
        OutputFormat::Text => {
            let result = result.parse()?;
            if !global.quiet {
                for warning in &result.warnings {
                    eprintln!("Warning: {warning}");
                }
            }
            print!("{}", render_test(&result));
        }
    }
    Ok(())
}

async fn backtest(args: BacktestArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed_with_timeout(&config, &global, |ctx| {
        ctx.timeout_secs.max(BACKTEST_TIMEOUT_SECS)
    })?;
    let mut request = read_request(&args.test, &s, global.output_version).await?;
    let zone = resolve_timezone(s.ctx.defaults.timezone.as_deref());
    let instant = |value: &str| {
        wall_clock_to_utc(value, zone).with_context(|| format!("Invalid time '{value}'"))
    };
    let window = match (&args.from, &args.to, &args.end) {
        (Some(from), Some(to), _) => {
            let (from, to) = (instant(from)?, instant(to)?);
            Some((to, Some(window_seconds(from, to)?)))
        }
        (_, _, Some(end)) => Some((instant(end)?, None)),
        _ => None,
    };
    if let Some((end, range_seconds)) = window {
        request["end_time"] = end.to_rfc3339_opts(SecondsFormat::Secs, true).into();
        if let Some(range_seconds) = range_seconds {
            request["range_seconds"] = range_seconds.into();
        }
    }
    if let Some(range) = args.range {
        request["range_seconds"] = range.seconds().into();
    }
    if let Some(frequency) = args.frequency {
        request["frequency_seconds"] = frequency.into();
    }
    let result = s
        .client
        .backtest_alert(&request)
        .await
        .map_err(|err| explain_alert_error(err, "backtest the alert rule", None, None))?;
    match args.test.output {
        OutputFormat::Json => println!("{}", serde_json::to_string_pretty(&result.raw)?),
        OutputFormat::Text => {
            let server_reports_warnings = result.raw["warnings"].is_array();
            let result = result.parse()?;
            if !global.quiet {
                for warning in backtest_warnings(&result, server_reports_warnings) {
                    eprintln!("warning: {warning}");
                }
            }
            let rule = RuleShape {
                lookback_seconds: request["lookback_seconds"].as_i64(),
                lowest_matters: matches!(
                    request["threshold_operator"].as_str(),
                    Some("lt" | "lte")
                ),
            };
            print!("{}", render_backtest(&result, &rule, &zone));
        }
    }
    Ok(())
}

fn explain_alert_error(
    err: logchef_core::Error,
    action: &str,
    alert_id: Option<i64>,
    creator_verb: Option<&str>,
) -> anyhow::Error {
    if err.is_scope_denied() {
        return anyhow::Error::new(err).context(format!("Failed to {action}"));
    }
    match err {
        logchef_core::Error::Api {
            status: Some(403),
            ref message,
            error_type,
            ..
        } if message
            .to_ascii_lowercase()
            .contains("only the creator or a global admin") =>
        {
            let text = if let (Some(id), Some(verb)) = (alert_id, creator_verb) {
                format!(
                    "Only the creator of alert rule {id} or a global admin can {verb} it. \
                     `logchef alerts get {id} --output json` shows created_by."
                )
            } else {
                message.clone()
            };
            anyhow::Error::new(ui::PlainApiError::new(Some(403), text, error_type))
        }
        logchef_core::Error::Api {
            status: Some(503),
            message,
            error_type,
            ..
        } if message.contains("Alerting is disabled") => {
            anyhow::Error::new(ui::PlainApiError::new(Some(503), message, error_type))
        }
        other => anyhow::Error::new(other).context(format!("Failed to {action}")),
    }
}

fn diff_update_envelope(
    before: Option<&serde_json::Value>,
    after: &serde_json::Value,
) -> (ui::WriteAction, Option<serde_json::Value>) {
    let Some(before_raw) = before else {
        return (ui::WriteAction::Updated, None);
    };
    let diff = diff_json_fields(before_raw, after, UPDATE_WRITABLE_KEYS);
    if diff.is_empty() {
        (ui::WriteAction::Unchanged, None)
    } else {
        (ui::WriteAction::Updated, Some(changes_to_json(&diff)))
    }
}

fn action_json(
    action: &str,
    id: Option<i64>,
    saved: bool,
    alert: Option<serde_json::Value>,
) -> serde_json::Value {
    serde_json::json!({
        "action": action,
        "id": id,
        "saved": saved,
        "alert": alert,
    })
}

fn dry_run_json(
    id: Option<i64>,
    alert: serde_json::Value,
    changes: Option<serde_json::Value>,
    test: serde_json::Value,
) -> serde_json::Value {
    let mut obj = serde_json::Map::new();
    obj.insert("action".to_owned(), "dry_run".into());
    obj.insert("id".to_owned(), id.into());
    obj.insert("saved".to_owned(), false.into());
    obj.insert("alert".to_owned(), alert);
    if let Some(changes) = changes {
        obj.insert("changes".to_owned(), changes);
    }
    obj.insert("test".to_owned(), test);
    serde_json::Value::Object(obj)
}

fn prepare_create_body(request: serde_json::Value, file: &str) -> Result<serde_json::Value> {
    let Some(obj) = request.as_object() else {
        return Err(logchef_core::Error::invalid_input(format!(
            "The request in '{file}' must be a JSON object, the body of POST /api/v1/alerts"
        ))
        .into());
    };
    for key in obj.keys() {
        if key != "source_id" && !UPDATE_WRITABLE_KEYS.contains(&key.as_str()) {
            return Err(logchef_core::Error::invalid_input(format!(
                "Unknown key \"{key}\" in '{file}'. If this field was added by a newer server, \
                 upgrade the Logchef CLI."
            ))
            .into());
        }
    }
    validate_alert_field_types(obj, file)?;
    Ok(request)
}

fn prepare_update_patch(
    request: serde_json::Value,
    file: &str,
) -> Result<(serde_json::Map<String, serde_json::Value>, Option<i64>)> {
    let serde_json::Value::Object(obj) = request else {
        return Err(logchef_core::Error::invalid_input(format!(
            "The request in '{file}' must be a JSON object, the body of PUT /api/v1/alerts/:id"
        ))
        .into());
    };
    let mut patch = serde_json::Map::new();
    let mut file_source_id = None;
    for (key, value) in obj {
        if READ_ONLY_ALERT_KEYS.contains(&key.as_str()) {
            continue;
        }
        if key == "source_id" {
            if !value.is_null() {
                let id = value.as_i64().filter(|id| *id > 0).ok_or_else(|| {
                    logchef_core::Error::invalid_input(format!(
                        "source_id in '{file}' must be a positive integer"
                    ))
                })?;
                file_source_id = Some(id);
            }
            continue;
        }
        if !UPDATE_WRITABLE_KEYS.contains(&key.as_str()) {
            return Err(logchef_core::Error::invalid_input(format!(
                "Unknown key \"{key}\" in '{file}'. If this field was added by a newer server, \
                 upgrade the Logchef CLI."
            ))
            .into());
        }
        patch.insert(key, value);
    }
    validate_alert_field_types(&patch, file)?;
    Ok((patch, file_source_id))
}

/// Parses a JSON integer the way Go's `encoding/json` does, including `-0`
/// (which `serde_json` reads as `-0.0`).
fn json_as_int(value: &serde_json::Value) -> Option<i64> {
    if let Some(n) = value.as_i64() {
        return Some(n);
    }
    if let Some(f) = value.as_f64()
        && f == 0.0
    {
        return Some(0);
    }
    None
}

/// Checks every non-null field against the exact Go type in `CreateAlertRequest`
/// / `UpdateAlertRequest` (`pkg/models/alerts.go`), matching Fiber/Go JSON
/// decoding (including `null` string-map values decoded as `""` and `-0`).
fn validate_alert_field_types(
    obj: &serde_json::Map<String, serde_json::Value>,
    file: &str,
) -> Result<()> {
    let bad = |msg: String| Err(logchef_core::Error::invalid_input(msg).into());
    for (key, value) in obj {
        if value.is_null() {
            continue;
        }
        match key.as_str() {
            "name" | "description" | "query_language" | "editor_mode" | "query"
            | "condition_json" | "threshold_operator" | "severity" | "generator_url"
            | "no_data_policy" => {
                if !value.is_string() {
                    return bad(format!("Invalid \"{key}\" in '{file}': expected a string"));
                }
            }
            "source_id" | "lookback_seconds" | "frequency_seconds" => {
                if json_as_int(value).is_none() {
                    return bad(format!(
                        "Invalid \"{key}\" in '{file}': expected an integer"
                    ));
                }
            }
            "threshold_value" => {
                if !value.as_f64().is_some_and(f64::is_finite) {
                    return bad(format!("Invalid \"{key}\" in '{file}': expected a number"));
                }
            }
            "is_active" | "notify_on_resolve" => {
                if !value.is_boolean() {
                    return bad(format!("Invalid \"{key}\" in '{file}': expected a boolean"));
                }
            }
            "labels" | "annotations" => {
                let Some(map) = value.as_object() else {
                    return bad(format!(
                        "Invalid \"{key}\" in '{file}': expected an object of string values"
                    ));
                };
                for (mk, mv) in map {
                    if !mv.is_string() && !mv.is_null() {
                        return bad(format!(
                            "Invalid \"{key}.{mk}\" in '{file}': expected a string"
                        ));
                    }
                }
            }
            "destination_ids" => {
                let Some(arr) = value.as_array() else {
                    return bad(format!(
                        "Invalid \"{key}\" in '{file}': expected an array of integer IDs"
                    ));
                };
                for item in arr {
                    if json_as_int(item).is_none() {
                        return bad(format!(
                            "Invalid \"{key}\" in '{file}': every entry must be an integer ID"
                        ));
                    }
                }
            }
            "group_by" => {
                let Some(arr) = value.as_array() else {
                    return bad(format!(
                        "Invalid \"{key}\" in '{file}': expected an array of strings"
                    ));
                };
                for item in arr {
                    if !item.is_string() {
                        return bad(format!(
                            "Invalid \"{key}\" in '{file}': every entry must be a string"
                        ));
                    }
                }
            }
            _ => {}
        }
    }
    Ok(())
}

fn check_update_source_id(
    alert_id: i64,
    existing_source_id: i64,
    file_source_id: Option<i64>,
) -> Result<()> {
    if let Some(sid) = file_source_id
        && sid != existing_source_id
    {
        return Err(logchef_core::Error::invalid_input(format!(
            "Alert rule {alert_id} belongs to source {existing_source_id}, not {sid}. \
             A rule cannot move between sources."
        ))
        .into());
    }
    Ok(())
}

fn build_test_request(rule: &serde_json::Value) -> serde_json::Value {
    let mut out = serde_json::Map::new();
    if let Some(obj) = rule.as_object() {
        for &key in TEST_QUERY_KEYS {
            if let Some(value) = obj.get(key)
                && !value.is_null()
            {
                out.insert(key.to_owned(), value.clone());
            }
        }
    }
    serde_json::Value::Object(out)
}

fn find_duplicate_alert<'a>(
    alerts: &'a [Alert],
    raw: &'a serde_json::Value,
    name: &str,
) -> Option<(&'a Alert, serde_json::Value)> {
    let target = name.trim();
    if target.is_empty() {
        return None;
    }
    let (idx, existing) = alerts
        .iter()
        .enumerate()
        .find(|(_, a)| a.name.trim() == target)?;
    let existing_raw = raw
        .as_array()
        .and_then(|arr| arr.get(idx))
        .cloned()
        .unwrap_or(serde_json::Value::Null);
    Some((existing, existing_raw))
}

/// The span from `from` to `to` in seconds, when it is one the server
/// replays.
fn window_seconds(from: DateTime<Utc>, to: DateTime<Utc>) -> Result<i64> {
    let seconds = (to - from).num_seconds();
    if seconds <= 0 {
        return Err(logchef_core::Error::invalid_input("--to must be after --from").into());
    }
    if !(BACKTEST_MIN_RANGE_SECS..=BACKTEST_MAX_RANGE_SECS).contains(&seconds) {
        return Err(logchef_core::Error::invalid_input(format!(
            "--from to --to spans {}; a backtest replays 1h to 7d. Pick a window in that span.",
            duration(seconds)
        ))
        .into());
    }
    Ok(seconds)
}

/// The server's warnings, with a coverage warning for older servers that
/// omit the field.
fn backtest_warnings(result: &BacktestResult, server_reports_warnings: bool) -> Vec<String> {
    if server_reports_warnings || result.coverage >= 1.0 {
        return result.warnings.clone();
    }
    vec![format!(
        "the evaluations read {} of the range, so an episode shorter than the {} step can be \
         missed. Replay a shorter window with --from/--to to read all of it.",
        percent(result.coverage),
        duration(result.step_seconds)
    )]
}

async fn fill_source_id(
    request: &mut serde_json::Value,
    scope: &SourceArgs,
    s: &session::AuthedSession,
    persist_cache: bool,
    output_version: OutputVersion,
) -> Result<()> {
    if request.get("source_id").is_none() {
        let Some(source) = scope
            .source
            .clone()
            .or_else(|| s.ctx.defaults.source_with_env())
        else {
            return Err(logchef_core::Error::invalid_input(
                "The request has no source_id. Add it to the request, or pass -S <source> \
                 (or set a default with `logchef config set source <id|name>`).",
            )
            .into());
        };
        let team = scope
            .team
            .clone()
            .or_else(|| s.ctx.defaults.team_with_env());
        let mut cache = if persist_cache {
            Cache::new(&s.ctx.server_url)
        } else {
            Cache::read_only(&s.ctx.server_url)
        };
        request["source_id"] =
            resolve_source_id(&s.client, &mut cache, team, source, output_version)
                .await?
                .into();
    }
    Ok(())
}

/// Reads the JSON request object from the file or stdin, and fills a missing
/// `source_id` from -S or the default source.
async fn read_request(
    args: &TestArgs,
    s: &session::AuthedSession,
    output_version: OutputVersion,
) -> Result<serde_json::Value> {
    let mut request = read_json_object(&args.file, "POST /api/v1/alerts/test")?;
    fill_source_id(&mut request, &args.scope, s, true, output_version).await?;
    Ok(request)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::commands::{DeleteConfirm, confirm_from_answer, delete_confirm_decision};
    use logchef_core::api::{AlertHistoryEntry, AlertInstance};
    use std::path::Path;

    #[test]
    fn durations_read_as_units() {
        assert_eq!(duration(0), "0s");
        assert_eq!(duration(90), "1m30s");
        assert_eq!(duration(3600), "1h");
        assert_eq!(duration(7 * 86_400 + 60), "7d1m");
    }

    #[test]
    fn coverage_rounds_as_the_server_warning_does() {
        // Go's %.0f of 100*coverage: nearest, an exact half to even.
        assert_eq!(percent(0.4167), "42%");
        assert_eq!(percent(0.0595), "6%");
        assert_eq!(percent(0.125), "12%");
        assert_eq!(percent(0.999), "<100%");
        assert_eq!(percent(1.0), "100%");
    }

    #[test]
    fn a_rule_row_shows_state_counts_and_threshold() {
        let alerts: Vec<Alert> = serde_json::from_value(serde_json::json!([{
            "id": 4, "source_id": 2, "name": "5xx burst", "severity": "critical",
            "threshold_operator": "gte", "threshold_value": 2.5, "lookback_seconds": 300,
            "frequency_seconds": 60, "is_active": true, "last_state": "firing",
            "instance_counts": {"firing": 2, "no_data": 0, "ok": 5}
        }]))
        .unwrap();
        let text = render_alerts(&alerts);
        let row = text.lines().nth(2).unwrap();
        assert!(row.contains("firing (2 firing, 0 no data, 5 ok)"), "{row}");
        assert!(row.contains(">= 2.5 over 5m every 1m"), "{row}");
        assert!(row.ends_with(" 2"), "{row}");
    }

    /// Pins UPDATE_WRITABLE_KEYS to `UpdateAlertRequest` in `pkg/models/alerts.go`.
    #[test]
    fn writable_keys_match_server_update_alert_request() {
        let path = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../pkg/models/alerts.go");
        let source = std::fs::read_to_string(&path).expect("read pkg/models/alerts.go");
        let (_, rest) = source
            .split_once("type UpdateAlertRequest struct {")
            .expect("UpdateAlertRequest");
        let mut go_keys = Vec::new();
        for line in rest.lines() {
            if line.trim() == "}" {
                break;
            }
            if let Some((_, tag)) = line.split_once("json:\"")
                && let Some((name, _)) = tag.split_once('"')
            {
                let key = name.split(',').next().unwrap_or("");
                if !key.is_empty() && key != "-" {
                    go_keys.push(key.to_owned());
                }
            }
        }
        go_keys.sort();
        let mut cli_keys: Vec<String> = UPDATE_WRITABLE_KEYS
            .iter()
            .map(|s| (*s).to_owned())
            .collect();
        cli_keys.sort();
        assert_eq!(cli_keys, go_keys);
    }

    #[test]
    fn create_and_update_key_validation() {
        let ok = prepare_create_body(
            serde_json::json!({"source_id": 2, "name": "5xx", "threshold_value": 10}),
            "rule.json",
        )
        .unwrap();
        assert!(ok.get("is_active").is_none());

        let err = prepare_create_body(
            serde_json::json!({"name": "5xx", "treshold_value": 10}),
            "rule.json",
        )
        .unwrap_err();
        let msg = format!("{err:#}");
        assert!(msg.contains("treshold_value"), "{msg}");
        assert!(msg.contains("upgrade"), "{msg}");

        let (patch, sid) = prepare_update_patch(
            serde_json::json!({
                "id": 4,
                "source_id": 2,
                "created_by": 1,
                "created_at": "2026-11-01T00:00:00Z",
                "updated_at": "2026-11-01T00:00:00Z",
                "last_state": "firing",
                "last_evaluated_at": "2026-11-01T00:00:00Z",
                "last_triggered_at": "2026-11-01T00:00:00Z",
                "instance_counts": {"firing": 1, "no_data": 0, "ok": 0},
                "threshold_value": 25
            }),
            "rule.json",
        )
        .unwrap();
        assert_eq!(sid, Some(2));
        assert_eq!(patch.len(), 1);
        assert_eq!(patch["threshold_value"], 25);

        let err = prepare_update_patch(serde_json::json!({"treshold_value": 25}), "patch.json")
            .unwrap_err();
        assert!(format!("{err:#}").contains("treshold_value"));

        assert!(check_update_source_id(4, 2, Some(2)).is_ok());
        let err = check_update_source_id(4, 2, Some(9)).unwrap_err();
        assert!(format!("{err:#}").contains("cannot move between sources"));
    }

    #[test]
    fn field_type_validation_matches_go_binding() {
        for bad in [
            serde_json::json!({"is_active": "false"}),
            serde_json::json!({"notify_on_resolve": 1}),
            serde_json::json!({"labels": {"env": 123}}),
            serde_json::json!({"annotations": ["not-a-map"]}),
            serde_json::json!({"destination_ids": ["3"]}),
            serde_json::json!({"group_by": [1]}),
            serde_json::json!({"frequency_seconds": "60"}),
            serde_json::json!({"threshold_value": "10"}),
            serde_json::json!({"name": 42}),
        ] {
            assert!(
                prepare_create_body(bad.clone(), "rule.json").is_err(),
                "create accepted {bad}"
            );
            assert!(
                prepare_update_patch(bad.clone(), "patch.json").is_err(),
                "update accepted {bad}"
            );
        }

        // Fiber/Go accepts null values inside string maps (decoded as "") and -0 for ints.
        let null_label = serde_json::json!({"labels": {"env": null}});
        assert!(prepare_create_body(null_label.clone(), "rule.json").is_ok());
        assert!(prepare_update_patch(null_label, "patch.json").is_ok());

        let neg_zero: serde_json::Value =
            serde_json::from_str(r#"{"lookback_seconds": -0}"#).unwrap();
        assert!(prepare_create_body(neg_zero.clone(), "rule.json").is_ok());
        assert!(prepare_update_patch(neg_zero, "patch.json").is_ok());
    }

    #[test]
    fn diff_alert_rules_compares_only_writable_fields() {
        let before = serde_json::json!({
            "id": 4,
            "source_id": 2,
            "name": "5xx spike",
            "query": "status>=500 | count()",
            "threshold_value": 50,
            "group_by": null,
            "destination_ids": [1],
            "instance_counts": {"firing": 1, "no_data": 0, "ok": 0},
            "updated_at": "2026-11-25T10:00:00Z"
        });
        let after = serde_json::json!({
            "id": 4,
            "source_id": 2,
            "name": "5xx spike",
            "query": "status>=500 | count() by host",
            "threshold_value": 50.0,
            "group_by": ["host"],
            "destination_ids": [1, 2],
            "updated_at": "2026-11-25T11:00:00Z"
        });
        let diff = diff_json_fields(&before, &after, UPDATE_WRITABLE_KEYS);
        assert_eq!(diff.len(), 3, "{diff:?}");
        assert_eq!(
            diff["query"],
            (
                serde_json::json!("status>=500 | count()"),
                serde_json::json!("status>=500 | count() by host"),
            )
        );
        assert_eq!(
            diff["group_by"],
            (serde_json::Value::Null, serde_json::json!(["host"]))
        );
        assert_eq!(
            diff["destination_ids"],
            (serde_json::json!([1]), serde_json::json!([1, 2]))
        );
    }

    #[test]
    fn duplicate_name_matching_is_trimmed_and_exact() {
        let raw = serde_json::json!([
            {
                "id": 4, "source_id": 2, "name": "5xx burst", "severity": "critical",
                "threshold_operator": "gt", "threshold_value": 10, "lookback_seconds": 300,
                "frequency_seconds": 60, "is_active": true, "last_state": "resolved"
            }
        ]);
        let parsed: Vec<Alert> = serde_json::from_value(raw.clone()).unwrap();
        assert!(find_duplicate_alert(&parsed, &raw, "  5xx burst  ").is_some());
        assert!(find_duplicate_alert(&parsed, &raw, "5XX burst").is_none());
        assert!(find_duplicate_alert(&parsed, &raw, "5xx").is_none());
    }

    #[test]
    fn delete_prompt_decision_covers_yes_tty_and_ci() {
        assert_eq!(
            delete_confirm_decision(true, false, true),
            DeleteConfirm::Proceed
        );
        assert_eq!(
            delete_confirm_decision(false, true, false),
            DeleteConfirm::Prompt
        );
        assert_eq!(
            delete_confirm_decision(false, true, true),
            DeleteConfirm::RefuseNonInteractive
        );
        assert_eq!(
            delete_confirm_decision(false, false, false),
            DeleteConfirm::RefuseNonInteractive
        );
        assert!(confirm_from_answer("y\n"));
        assert!(confirm_from_answer("YES\n"));
        assert!(!confirm_from_answer("\n"));
        assert!(!confirm_from_answer("no\n"));
    }

    #[test]
    fn action_json_shapes_always_include_documented_keys() {
        let alert = serde_json::json!({"id": 12, "name": "5xx"});
        let created = action_json("created", Some(12), true, Some(alert.clone()));
        assert_eq!(
            created,
            serde_json::json!({"action": "created", "id": 12, "saved": true, "alert": alert})
        );

        let resolved = action_json("resolved", Some(4), true, None);
        assert_eq!(
            resolved,
            serde_json::json!({"action": "resolved", "id": 4, "saved": true, "alert": null})
        );

        let create_dry = dry_run_json(None, alert.clone(), None, serde_json::json!({"value": 12}));
        assert_eq!(
            create_dry,
            serde_json::json!({
                "action": "dry_run",
                "id": null,
                "saved": false,
                "alert": alert,
                "test": {"value": 12}
            })
        );

        let update_dry = dry_run_json(
            Some(4),
            alert.clone(),
            Some(serde_json::json!({"threshold_value": {"from": 10, "to": 25}})),
            serde_json::json!({"value": 12}),
        );
        assert_eq!(
            update_dry,
            serde_json::json!({
                "action": "dry_run",
                "id": 4,
                "saved": false,
                "alert": alert,
                "changes": {"threshold_value": {"from": 10, "to": 25}},
                "test": {"value": 12}
            })
        );
    }

    #[test]
    fn render_detail_history_and_instances_text() {
        let alert: Alert = serde_json::from_value(serde_json::json!({
            "id": 4, "source_id": 2, "name": "5xx burst", "description": "high 5xx",
            "query_language": "logchefql", "editor_mode": "condition",
            "query": "status>=500 | count() as value by service",
            "threshold_operator": "gt", "threshold_value": 10, "lookback_seconds": 300,
            "frequency_seconds": 60, "severity": "critical", "group_by": ["service"],
            "no_data_policy": "zero", "notify_on_resolve": true, "destination_ids": [3],
            "labels": {"env": "prod"}, "is_active": true, "last_state": "firing",
            "created_by": 7, "instance_counts": {"firing": 1, "no_data": 0, "ok": 2}
        }))
        .unwrap();
        let detail = render_alert_detail(&alert, &Utc);
        for line in [
            "ID:               4",
            "Name:             5xx burst",
            "Source:           2",
            "Active:           yes",
            "Threshold:        > 10 over 5m every 1m",
            "Group by:         service",
            "Destinations:     3",
            "Labels:           env=prod",
            "Created by:       7",
        ] {
            assert!(detail.contains(line), "{line}:\n{detail}");
        }

        let history: Vec<AlertHistoryEntry> = serde_json::from_value(serde_json::json!([{
            "id": 11, "alert_id": 4, "group_key": "[\"api\"]",
            "group": {"service": "api"}, "status": "triggered",
            "triggered_at": "2026-11-25T10:00:00Z", "value": 14.0,
            "message": "threshold exceeded",
            "deliveries": [{"destination_id": 3, "destination_name": "oncall", "status": "sent"}]
        }]))
        .unwrap();
        let hist_text = render_history(&history, &Utc);
        assert!(hist_text.contains("triggered"), "{hist_text}");
        assert!(hist_text.contains("service=api"), "{hist_text}");
        assert!(hist_text.contains("1/1 sent"), "{hist_text}");
        assert!(hist_text.contains("threshold exceeded"), "{hist_text}");

        let instances: Vec<AlertInstance> = serde_json::from_value(serde_json::json!([{
            "alert_id": 4, "group_key": "[\"api\"]", "group": {"service": "api"},
            "state": "firing", "value": 14.0,
            "state_since": "2026-11-25T10:00:00Z",
            "last_seen_at": "2026-11-25T10:05:00Z"
        }]))
        .unwrap();
        let inst_text = render_instances(&instances, &Utc);
        assert!(inst_text.contains("firing"), "{inst_text}");
        assert!(inst_text.contains("[\"api\"]"), "{inst_text}");
        assert!(inst_text.contains("2026-11-25 10:00:00"), "{inst_text}");
    }

    #[test]
    fn creator_and_alerting_disabled_errors_preserve_metadata_without_hint() {
        let err = explain_alert_error(
            logchef_core::Error::api_with_type(
                Some(403),
                "Only the creator or a global admin can edit this alert",
                Some("AuthorizationError".into()),
            ),
            "update alert rule",
            Some(4),
            Some("edit"),
        );
        assert_eq!(
            format!("{err:#}"),
            "Only the creator of alert rule 4 or a global admin can edit it. `logchef alerts get 4 --output json` shows created_by."
        );
        assert_eq!(ui::hint_for_error(&err), None);
        assert_eq!(ui::stderr_json_error(&err)["error"]["status"], 403);
        assert_eq!(
            ui::stderr_json_error(&err)["error"]["error_type"],
            "AuthorizationError"
        );

        let err = explain_alert_error(
            logchef_core::Error::api_with_type(
                Some(503),
                "Alerting is disabled on this server. Set alerts.enabled = true (or LOGCHEF_ALERTS__ENABLED=true) and restart to enable.",
                Some("GeneralError".into()),
            ),
            "create alert rule",
            None,
            None,
        );
        assert_eq!(ui::hint_for_error(&err), None);
        assert_eq!(ui::stderr_json_error(&err)["error"]["status"], 503);
        assert_eq!(
            ui::stderr_json_error(&err)["error"]["error_type"],
            "GeneralError"
        );
    }

    #[test]
    fn preview_404_and_405_map_to_too_old_except_alert_not_found() {
        let err_405 = explain_preview_error(
            logchef_core::Error::api(Some(405), "HTTP 405: Method Not Allowed"),
            None,
            None,
        );
        assert!(format!("{err_405:#}").contains("too old for --dry-run"));
        assert_eq!(ui::stderr_json_error(&err_405)["error"]["status"], 405);

        let err_route_404 = explain_preview_error(
            logchef_core::Error::api(Some(404), "HTTP 404: Cannot PUT /api/v1/alerts/4/preview"),
            Some(4),
            Some("edit"),
        );
        assert!(format!("{err_route_404:#}").contains("too old for --dry-run"));
        assert_eq!(
            ui::stderr_json_error(&err_route_404)["error"]["status"],
            404
        );

        // An older Logchef answers an unknown /api route from its catch-all.
        let err_catch_all = explain_preview_error(
            logchef_core::Error::api_with_type(
                Some(404),
                "API route not found",
                Some("NotFoundError".into()),
            ),
            Some(4),
            Some("edit"),
        );
        assert!(format!("{err_catch_all:#}").contains("too old for --dry-run"));
        assert_eq!(
            ui::stderr_json_error(&err_catch_all)["error"]["error_type"],
            "unsupported_server"
        );

        let err_missing_alert = explain_preview_error(
            logchef_core::Error::api_with_type(
                Some(404),
                "Alert not found",
                Some("NotFoundError".into()),
            ),
            Some(4),
            Some("edit"),
        );
        assert!(format!("{err_missing_alert:#}").contains("Alert not found"));
        assert!(!format!("{err_missing_alert:#}").contains("too old"));
        assert_eq!(
            ui::stderr_json_error(&err_missing_alert)["error"]["error_type"],
            "NotFoundError"
        );
    }
}
