use anyhow::{Context, Result};
use clap::{Args, Subcommand};
use logchef_core::Config;
use logchef_core::api::AlertSilence;
use logchef_core::cache::Cache;

use crate::cli::{GlobalArgs, OutputVersion};
use crate::commands::{
    changes_to_json, confirm_delete, diff_json_fields, read_json_object, resolve_source_id,
};
use crate::session;
use crate::ui;

/// Writable fields of `AlertSilenceRequest` (`pkg/models/silences.go`).
const SILENCE_WRITABLE_KEYS: &[&str] = &[
    "alert_id",
    "comment",
    "ends_at",
    "matchers",
    "schedule_kind",
    "source_id",
    "starts_at",
    "weekly",
];

/// Fixed fields of `SilenceWeeklyWindow` (`pkg/models/silences.go`).
const SILENCE_WEEKLY_KEYS: &[&str] = &["duration_minutes", "start", "timezone", "weekdays"];

/// Read-only fields returned by `GET /api/v1/alert-silences`, dropped on
/// `update` so an entry from `silences list --output json` works directly.
const SILENCE_READ_ONLY_KEYS: &[&str] = &["active", "created_at", "created_by", "id", "updated_at"];

#[derive(Args)]
#[command(after_help = "EXAMPLES:
  # List the silences of a source, and whether each mutes now
  logchef silences list -t platform -S app-logs
  logchef silences list -S 2 --output json

  # Create a silence from a JSON file or stdin
  logchef silences create -f silence.json -S app-logs

  # Replace a silence by ID (the file holds the full silence definition)
  logchef silences update 3 -f silence.json -S app-logs

  # Delete a silence by ID
  logchef silences delete 3 --yes

A silence file holds the JSON body of POST /api/v1/alert-silences. A missing
source_id comes from -S (or the default source). Writes (create, update,
delete) need an API token with alerts:write (--token or LOGCHEF_AUTH_TOKEN);
a `logchef auth` sign-in runs `list` only.")]
pub struct SilencesArgs {
    #[command(subcommand)]
    command: SilencesCommand,
}

#[derive(Subcommand)]
enum SilencesCommand {
    /// List the alert silences of a source.
    List(ListArgs),
    /// Create an alert silence from a JSON file or stdin.
    Create(CreateArgs),
    /// Replace an alert silence by ID from a JSON file or stdin.
    Update(UpdateArgs),
    /// Delete an alert silence by ID.
    Delete(DeleteArgs),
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
struct CreateArgs {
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
struct UpdateArgs {
    /// Silence ID
    id: i64,

    #[command(flatten)]
    scope: SourceArgs,

    /// JSON request body, a file path or - for stdin (replaces the whole silence)
    #[arg(long, short = 'f')]
    file: String,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Args)]
struct DeleteArgs {
    /// Silence ID
    id: i64,

    /// Skip the confirmation prompt
    #[arg(long)]
    yes: bool,

    /// Output format
    #[arg(long, default_value = "text")]
    output: OutputFormat,
}

#[derive(Clone, Copy, Debug, clap::ValueEnum)]
enum OutputFormat {
    Text,
    Json,
}

pub async fn run(args: SilencesArgs, global: GlobalArgs) -> Result<()> {
    match args.command {
        SilencesCommand::List(args) => list(args, global).await,
        SilencesCommand::Create(args) => create(args, global).await,
        SilencesCommand::Update(args) => update(args, global).await,
        SilencesCommand::Delete(args) => delete(args, global).await,
    }
}

async fn list(args: ListArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let source = args
        .scope
        .source
        .or_else(|| s.ctx.defaults.source_with_env())
        .ok_or_else(|| {
            logchef_core::Error::invalid_input(
                "Source not specified. Use --source or set defaults.source. List sources with 'logchef sources --team <team>'.",
            )
        })?;
    let team = args.scope.team.or_else(|| s.ctx.defaults.team_with_env());
    let mut cache = Cache::new(&s.ctx.server_url);
    let source_id =
        resolve_source_id(&s.client, &mut cache, team, source, global.output_version).await?;
    let silences = s
        .client
        .list_silences(source_id)
        .await
        .map_err(|err| explain_silence_error(err, "list silences"))?;
    match args.output {
        OutputFormat::Json => println!("{}", serde_json::to_string_pretty(&silences.raw)?),
        OutputFormat::Text => print!("{}", render(&silences.parse()?)),
    }
    Ok(())
}

async fn create(args: CreateArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let raw = read_json_object(&args.file, "POST /api/v1/alert-silences")?;
    let mut request = prepare_silence_body(raw, &args.file, false)?;
    fill_source_id(&mut request, &args.scope, &s, true, global.output_version).await?;

    let created = s
        .client
        .create_silence(&request)
        .await
        .map_err(|err| explain_silence_error(err, "create silence"))?;
    let parsed = created.parse()?;
    match args.output {
        OutputFormat::Json => {
            ui::print_write(
                global.output_version,
                silence_action_json("created", parsed.id, true, Some(created.raw.clone())),
                ui::WriteEnvelope::new(ui::WriteAction::Created, false, created.raw),
            )?;
        }
        OutputFormat::Text => {
            println!(
                "Created silence {} on source {}.",
                parsed.id, parsed.source_id
            );
        }
    }
    Ok(())
}

async fn update(args: UpdateArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let raw = read_json_object(&args.file, "PUT /api/v1/alert-silences/:id")?;
    let mut request = prepare_silence_body(raw, &args.file, true)?;
    fill_source_id(&mut request, &args.scope, &s, false, global.output_version).await?;

    let before = if global.output_version.is_v2()
        && matches!(args.output, OutputFormat::Json)
        && let Some(source_id) = request.get("source_id").and_then(|v| v.as_i64())
    {
        s.client
            .list_silences(source_id)
            .await
            .ok()
            .and_then(|list| {
                list.raw
                    .as_array()
                    .and_then(|arr| {
                        arr.iter()
                            .find(|item| item.get("id").and_then(|v| v.as_i64()) == Some(args.id))
                    })
                    .cloned()
            })
    } else {
        None
    };

    let updated = s
        .client
        .update_silence(args.id, &request)
        .await
        .map_err(|err| explain_silence_error(err, "update silence"))?;
    let parsed = updated.parse()?;
    match args.output {
        OutputFormat::Json => {
            let (v2_action, v2_changes) = match before.as_ref() {
                Some(before_raw) => {
                    let diff = diff_json_fields(before_raw, &updated.raw, SILENCE_WRITABLE_KEYS);
                    if diff.is_empty() {
                        (ui::WriteAction::Unchanged, None)
                    } else {
                        (ui::WriteAction::Updated, Some(changes_to_json(&diff)))
                    }
                }
                None => (ui::WriteAction::Updated, None),
            };
            ui::print_write(
                global.output_version,
                silence_action_json("updated", parsed.id, true, Some(updated.raw.clone())),
                ui::WriteEnvelope::new(v2_action, false, updated.raw).with_changes(v2_changes),
            )?;
        }
        OutputFormat::Text => {
            println!(
                "Updated silence {} on source {}.",
                parsed.id, parsed.source_id
            );
        }
    }
    Ok(())
}

async fn delete(args: DeleteArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;

    confirm_delete(
        args.yes,
        &format!("silence {}", args.id),
        &format!("Delete silence {}? [y/N] ", args.id),
    )?;

    s.client
        .delete_silence(args.id)
        .await
        .map_err(|err| explain_silence_error(err, "delete silence"))?;

    match args.output {
        OutputFormat::Json => {
            ui::print_write(
                global.output_version,
                silence_action_json("deleted", args.id, true, None),
                ui::WriteEnvelope::new(
                    ui::WriteAction::Deleted,
                    false,
                    serde_json::json!({"id": args.id}),
                ),
            )?;
        }
        OutputFormat::Text => {
            println!("Deleted silence {}.", args.id);
        }
    }
    Ok(())
}

fn explain_silence_error(err: logchef_core::Error, action: &str) -> anyhow::Error {
    if err.is_scope_denied() {
        return anyhow::Error::new(err).context(format!("Failed to {action}"));
    }
    match err {
        logchef_core::Error::Api {
            status: Some(403),
            message,
            error_type,
            ..
        } if message
            .to_ascii_lowercase()
            .contains("only the creator of a silence") =>
        {
            anyhow::Error::new(ui::PlainApiError::new(Some(403), message, error_type))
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

fn silence_action_json(
    action: &str,
    id: i64,
    saved: bool,
    silence: Option<serde_json::Value>,
) -> serde_json::Value {
    serde_json::json!({
        "action": action,
        "id": id,
        "saved": saved,
        "silence": silence,
    })
}

fn prepare_silence_body(
    request: serde_json::Value,
    file: &str,
    drop_read_only: bool,
) -> Result<serde_json::Value> {
    let serde_json::Value::Object(obj) = request else {
        return Err(logchef_core::Error::invalid_input(format!(
            "The request in '{file}' must be a JSON object"
        ))
        .into());
    };
    let mut cleaned = serde_json::Map::new();
    for (key, value) in obj {
        if drop_read_only && SILENCE_READ_ONLY_KEYS.contains(&key.as_str()) {
            continue;
        }
        if !SILENCE_WRITABLE_KEYS.contains(&key.as_str()) {
            return Err(logchef_core::Error::invalid_input(format!(
                "Unknown key \"{key}\" in '{file}'. If this field was added by a newer server, \
                 upgrade the Logchef CLI."
            ))
            .into());
        }
        if key == "weekly" && !value.is_null() {
            let Some(weekly_obj) = value.as_object() else {
                return Err(logchef_core::Error::invalid_input(format!(
                    "Invalid \"weekly\" in '{file}': expected a JSON object"
                ))
                .into());
            };
            for wkey in weekly_obj.keys() {
                if !SILENCE_WEEKLY_KEYS.contains(&wkey.as_str()) {
                    return Err(logchef_core::Error::invalid_input(format!(
                        "Unknown key \"weekly.{wkey}\" in '{file}'. If this field was added by a \
                         newer server, upgrade the Logchef CLI."
                    ))
                    .into());
                }
            }
        }
        cleaned.insert(key, value);
    }
    Ok(serde_json::Value::Object(cleaned))
}

async fn fill_source_id(
    request: &mut serde_json::Value,
    scope: &SourceArgs,
    s: &session::AuthedSession,
    required: bool,
    output_version: OutputVersion,
) -> Result<()> {
    if request.get("source_id").is_none() {
        let source = scope
            .source
            .clone()
            .or_else(|| s.ctx.defaults.source_with_env());
        match source {
            Some(source) => {
                let team = scope
                    .team
                    .clone()
                    .or_else(|| s.ctx.defaults.team_with_env());
                let mut cache = Cache::new(&s.ctx.server_url);
                request["source_id"] =
                    resolve_source_id(&s.client, &mut cache, team, source, output_version)
                        .await?
                        .into();
            }
            None if required => {
                return Err(logchef_core::Error::invalid_input(
                    "The request has no source_id. Add it to the request, or pass -S <source> \
                     (or set a default with `logchef config set source <id|name>`).",
                )
                .into());
            }
            None => {}
        }
    }
    Ok(())
}

fn render(silences: &[AlertSilence]) -> String {
    if silences.is_empty() {
        return "No silences found.\n".to_owned();
    }
    let mut out = format!(
        "{:<6} {:<10} {:<30} {:<58} {:<7} COMMENT\n{}\n",
        "ID",
        "RULE",
        "MATCHERS",
        "SCHEDULE",
        "ACTIVE",
        "-".repeat(142)
    );
    for silence in silences {
        let rule = silence
            .alert_id
            .map_or("all rules".to_owned(), |id| id.to_string());
        let matchers = if silence.matchers.is_empty() {
            "(every instance)".to_owned()
        } else {
            silence
                .matchers
                .iter()
                .map(|(k, v)| format!("{k}={v}"))
                .collect::<Vec<_>>()
                .join(", ")
        };
        out.push_str(&format!(
            "{:<6} {:<10} {:<30} {:<58} {:<7} {}\n",
            silence.id,
            rule,
            ui::truncate(&matchers, 30),
            ui::truncate(&schedule(silence), 58),
            if silence.active { "yes" } else { "no" },
            ui::truncate(&silence.comment, 40)
        ));
    }
    out
}

fn schedule(silence: &AlertSilence) -> String {
    const DAYS: [&str; 7] = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
    let at = |t: &Option<chrono::DateTime<chrono::Utc>>| {
        t.map_or("?".to_owned(), |t| t.format("%Y-%m-%d %H:%M").to_string())
    };
    match (&silence.weekly, silence.schedule_kind.as_str()) {
        (Some(w), "weekly") => {
            let days: Vec<&str> = w
                .weekdays
                .iter()
                .filter_map(|d| DAYS.get(usize::from(*d)).copied())
                .collect();
            format!(
                "weekly {} {} +{}m {}",
                days.join(","),
                w.start,
                w.duration_minutes,
                w.timezone
            )
        }
        (_, "once") => format!(
            "once {} to {} UTC",
            at(&silence.starts_at),
            at(&silence.ends_at)
        ),
        (_, other) => other.to_owned(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::Path;

    fn go_struct_keys(source: &str, header: &str) -> Vec<String> {
        let (_, rest) = source
            .split_once(header)
            .unwrap_or_else(|| panic!("missing {header}"));
        let mut keys = Vec::new();
        for line in rest.lines() {
            if line.trim() == "}" {
                break;
            }
            if let Some((_, tag)) = line.split_once("json:\"")
                && let Some((name, _)) = tag.split_once('"')
            {
                let key = name.split(',').next().unwrap_or("");
                if !key.is_empty() && key != "-" {
                    keys.push(key.to_owned());
                }
            }
        }
        keys.sort();
        keys
    }

    #[test]
    fn schedules_read_as_once_or_weekly() {
        let silences: Vec<AlertSilence> = serde_json::from_value(serde_json::json!([
            {"id": 1, "matchers": {}, "comment": "", "schedule_kind": "once",
             "starts_at": "2026-11-25T08:00:00Z", "ends_at": "2026-11-25T10:30:00Z", "active": true},
            {"id": 2, "alert_id": 4, "matchers": {"service": "api"}, "comment": "deploys",
             "schedule_kind": "weekly",
             "weekly": {"weekdays": [1, 3], "start": "22:00", "duration_minutes": 90,
                        "timezone": "Asia/Kolkata"},
             "active": false}
        ]))
        .unwrap();
        assert_eq!(
            schedule(&silences[0]),
            "once 2026-11-25 08:00 to 2026-11-25 10:30 UTC"
        );
        assert_eq!(
            schedule(&silences[1]),
            "weekly Mon,Wed 22:00 +90m Asia/Kolkata"
        );
    }

    /// Pins SILENCE_WRITABLE_KEYS and SILENCE_WEEKLY_KEYS to `pkg/models/silences.go`.
    #[test]
    fn writable_and_weekly_keys_match_server_models() {
        let path = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../pkg/models/silences.go");
        let source = std::fs::read_to_string(&path).expect("read pkg/models/silences.go");

        let go_req = go_struct_keys(&source, "type AlertSilenceRequest struct {");
        let mut cli_req: Vec<String> = SILENCE_WRITABLE_KEYS
            .iter()
            .map(|s| (*s).to_owned())
            .collect();
        cli_req.sort();
        assert_eq!(cli_req, go_req);

        let go_weekly = go_struct_keys(&source, "type SilenceWeeklyWindow struct {");
        let mut cli_weekly: Vec<String> = SILENCE_WEEKLY_KEYS
            .iter()
            .map(|s| (*s).to_owned())
            .collect();
        cli_weekly.sort();
        assert_eq!(cli_weekly, go_weekly);
    }

    #[test]
    fn silence_key_validation_checks_weekly_and_allows_arbitrary_matchers() {
        let err = prepare_silence_body(
            serde_json::json!({"comment": "maint", "shedule_kind": "once"}),
            "silence.json",
            false,
        )
        .unwrap_err();
        assert!(format!("{err:#}").contains("shedule_kind"));

        let err = prepare_silence_body(
            serde_json::json!({
                "comment": "deploys",
                "schedule_kind": "weekly",
                "weekly": {"weekdays": [1], "start": "22:00", "duration_mins": 60, "timezone": "UTC"}
            }),
            "silence.json",
            false,
        )
        .unwrap_err();
        assert!(format!("{err:#}").contains("weekly.duration_mins"));

        let ok = prepare_silence_body(
            serde_json::json!({
                "source_id": 2,
                "comment": "deploys",
                "matchers": {"service": "api", "custom_label": "v1"},
                "schedule_kind": "weekly",
                "weekly": {"weekdays": [1], "start": "22:00", "duration_minutes": 60, "timezone": "UTC"}
            }),
            "silence.json",
            false,
        )
        .unwrap();
        assert_eq!(ok["matchers"]["custom_label"], "v1");

        let cleaned = prepare_silence_body(
            serde_json::json!({
                "id": 3, "active": true, "created_by": 1,
                "created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-01T00:00:00Z",
                "source_id": 2, "comment": "maint", "schedule_kind": "once"
            }),
            "silence.json",
            true,
        )
        .unwrap();
        assert_eq!(
            cleaned,
            serde_json::json!({"source_id": 2, "comment": "maint", "schedule_kind": "once"})
        );
    }

    #[test]
    fn silence_creator_error_preserves_metadata_without_hint() {
        let err = explain_silence_error(
            logchef_core::Error::api_with_type(
                Some(403),
                "only the creator of a silence or a global admin can change it",
                Some("AuthorizationError".into()),
            ),
            "delete silence",
        );
        assert_eq!(
            format!("{err:#}"),
            "only the creator of a silence or a global admin can change it"
        );
        assert_eq!(ui::hint_for_error(&err), None);
        assert_eq!(ui::stderr_json_error(&err)["error"]["status"], 403);
        assert_eq!(
            ui::stderr_json_error(&err)["error"]["error_type"],
            "AuthorizationError"
        );
    }

    #[test]
    fn silence_action_json_always_includes_silence_key() {
        let silence = serde_json::json!({"id": 3, "source_id": 2});
        assert_eq!(
            silence_action_json("created", 3, true, Some(silence.clone())),
            serde_json::json!({"action": "created", "id": 3, "saved": true, "silence": silence})
        );
        assert_eq!(
            silence_action_json("deleted", 3, true, None),
            serde_json::json!({"action": "deleted", "id": 3, "saved": true, "silence": null})
        );
    }
}
