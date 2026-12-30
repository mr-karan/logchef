use anyhow::Result;
use chrono::{DateTime, Utc};
use clap::{Args, Subcommand};
use logchef_core::Config;
use logchef_core::api::{Client, Report, ReportAction, ReportRun, ReportSchedule};
use logchef_core::auth::API_TOKENS_PAGE;

use super::documents::{DeleteArgs, Input, Output, Target, document_session};
use crate::cli::GlobalArgs;
use crate::ui::{self, WriteAction};

#[derive(Args)]
#[command(after_help = format!("EXAMPLES:
  # Your reports, with their next and last run
  logchef reports list

  # Reports other people send to you
  logchef reports list --scope received

  # The last 20 runs of report 4, with panel and delivery counts
  logchef reports runs 4

  # Send report 4 to yourself now, then to every recipient
  logchef reports run 4
  logchef reports run 4 --all

Reports need an API token with the reports:read scope (reports:write for
`run`), or *. Pass it with --token or LOGCHEF_AUTH_TOKEN. Create one under
{API_TOKENS_PAGE}. A `logchef auth`
sign-in cannot reach reports."))]
pub struct ReportsArgs {
    #[command(subcommand)]
    command: ReportsCommand,
    #[arg(long, global = true, default_value = "table")]
    output: OutputFormat,
}

#[derive(Subcommand)]
enum ReportsCommand {
    /// List reports: yours, the ones sent to you, or all (global admins).
    List(ListArgs),
    /// List the runs of a report, newest first. Owner or global admin.
    Runs(RunsArgs),
    /// Show report details
    Get(Target),
    /// List users and teams available as recipients
    RecipientOptions,
    /// Schedule a report from JSON
    Create(Input),
    /// Replace all report fields, including recipients
    Update {
        #[command(flatten)]
        target: Target,
        #[command(flatten)]
        input: Input,
    },
    /// Stop scheduled delivery
    Pause(Target),
    /// Resume scheduled delivery
    Resume(Target),
    /// Take ownership of a report
    Claim(Target),
    /// Render the email without sending it
    PreviewEmail(Target),
    /// Delete the report
    Delete {
        #[command(flatten)]
        target: Target,
        #[command(flatten)]
        delete: DeleteArgs,
    },
    /// Remove yourself as a direct recipient
    Leave {
        #[command(flatten)]
        target: Target,
        #[command(flatten)]
        delete: DeleteArgs,
    },
    /// Send real email now to yourself or, with --all, every recipient.
    Run(RunArgs),
}

#[derive(Args)]
struct ListArgs {
    /// Which reports to list.
    #[arg(long, default_value = "mine")]
    scope: Scope,
}

#[derive(Args)]
struct RunsArgs {
    #[command(flatten)]
    target: Target,

    /// Maximum number of runs, 1 to 100.
    #[arg(long, short = 'l', default_value_t = 20)]
    limit: u32,
    /// Show runs older than this run ID
    #[arg(long,visible_alias="before",value_parser=clap::value_parser!(i64).range(1..))]
    cursor: Option<i64>,
    /// Return all retained runs, ignoring --limit
    #[arg(long)]
    all: bool,
}

#[derive(Args)]
struct RunArgs {
    #[command(flatten)]
    target: Target,

    /// Send to every recipient instead of only to you.
    #[arg(long)]
    all: bool,
}

#[derive(Clone, Copy, Debug, clap::ValueEnum)]
enum Scope {
    /// Reports you own.
    Mine,
    /// Reports sent to you that you do not own.
    Received,
    /// Every report. Global admins only.
    All,
}

impl Scope {
    fn as_str(self) -> &'static str {
        match self {
            Scope::Mine => "mine",
            Scope::Received => "received",
            Scope::All => "all",
        }
    }
}

#[derive(Clone, Copy, Debug, clap::ValueEnum)]
enum OutputFormat {
    Table,
    Json,
}

pub async fn run(args: ReportsArgs, global: GlobalArgs) -> Result<()> {
    use ReportsCommand::*;
    let version = global.output_version;
    let output = match args.output {
        OutputFormat::Table => Output::Text,
        OutputFormat::Json => Output::Json,
    };
    let scope = match &args.command {
        List(..) | Runs(..) | Get(..) | RecipientOptions | PreviewEmail(..) => None,
        _ => Some("reports:write"),
    };
    let s = document_session(&Config::load()?, &global, scope)?;
    let c = &s.client;
    match args.command {
        List(a) => list(a, c, args.output).await,
        Runs(a) => runs(a, c, args.output, version).await,
        Run(a) => {
            let id = resolve(c, &a.target, "mine").await?;
            let data = c
                .run_report(id, a.all)
                .await
                .map_err(|err| explain(err, "start the run", Some(id), "reports:write"))?;
            let to = if a.all { "every recipient" } else { "you" };
            if output == Output::Text {
                let run = data.parse()?;
                println!(
                    "Started run {} of report {}, sending to {to}. It finishes in the background. Check it with `logchef reports runs {}`.",
                    run.id, run.report_id, run.report_id
                );
                return Ok(());
            }
            ui::print_write(
                version,
                data.raw.clone(),
                ui::WriteEnvelope::new(WriteAction::Sent, false, data.raw),
            )
        }
        Get(t) => output.value(c.get_report(resolve(c, &t, "mine").await?).await?),
        RecipientOptions => output.value(c.report_recipient_options().await?),
        Create(input) => output.mutation(
            version,
            WriteAction::Created,
            c.create_report(&input.read("report", KEYS)?).await?,
            None,
            &[],
        ),
        Update { target, input } => {
            let body = input.read("report", KEYS)?;
            let id = resolve(c, &target, "mine").await?;
            let before = output.before(version, c.get_report(id)).await?;
            output.mutation(
                version,
                WriteAction::Updated,
                c.update_report(id, &body).await?,
                before,
                KEYS,
            )
        }
        PreviewEmail(t) => output.value(
            c.report_action(resolve(c, &t, "mine").await?, ReportAction::PreviewEmail)
                .await?,
        ),
        Pause(ref t) | Resume(ref t) | Claim(ref t) => {
            let id = resolve(
                c,
                t,
                if matches!(args.command, Claim(_)) {
                    "all"
                } else {
                    "mine"
                },
            )
            .await?;
            let action = match args.command {
                Pause(_) => ReportAction::Pause,
                Resume(_) => ReportAction::Resume,
                _ => ReportAction::Claim,
            };
            let before = output.before(version, c.get_report(id)).await?;
            output.mutation(
                version,
                WriteAction::Updated,
                c.report_action(id, action).await?,
                before,
                &["state", "owner", "pause_reason", "next_run_at"],
            )
        }
        Delete { target, delete } => {
            let id = resolve(c, &target, "mine").await?;
            delete
                .run(
                    &format!("report {id}"),
                    c.delete_report(id),
                    output,
                    version,
                )
                .await
        }
        Leave { target, delete } => {
            let id = resolve(c, &target, "received").await?;
            delete
                .run(
                    &format!("your subscription to report {id}"),
                    c.leave_report(id),
                    output,
                    version,
                )
                .await
        }
    }
}

const KEYS: &[&str] = &[
    "name",
    "source",
    "schedule",
    "timezone",
    "time_range",
    "range_anchor",
    "variables",
    "max_rows",
    "skip_if_empty",
    "attach_csv",
    "recipients",
];

async fn resolve(client: &Client, target: &Target, scope: &str) -> Result<i64> {
    target
        .resolve("report", client.list_reports(scope), |r| (r.id, &r.name))
        .await
}

async fn list(args: ListArgs, client: &Client, output: OutputFormat) -> Result<()> {
    let reports = client
        .list_reports(args.scope.as_str())
        .await
        .map_err(|err| explain(err, "list reports", None, "reports:read"))?;
    match output {
        OutputFormat::Json => println!("{}", serde_json::to_string_pretty(&reports)?),
        OutputFormat::Table => print!("{}", render_reports(&reports)),
    }
    Ok(())
}

async fn runs(
    args: RunsArgs,
    client: &Client,
    output: OutputFormat,
    version: crate::cli::OutputVersion,
) -> Result<()> {
    const RETAINED: u32 = 100;
    let limit = if args.all { RETAINED } else { args.limit };
    if !(1..=RETAINED).contains(&limit) {
        return Err(logchef_core::Error::invalid_input("--limit must be 1 to 100").into());
    }
    let id = resolve(client, &args.target, "mine").await?;
    // The server keeps at most 100 completed runs. Look ahead by one
    // so a full final page does not advertise an empty next page.
    let paged = version.is_v2() && matches!(output, OutputFormat::Json);
    let take = if paged {
        (limit + 1).min(RETAINED)
    } else {
        limit
    };
    let mut runs = client
        .report_runs_before(id, take, args.cursor)
        .await
        .map_err(|err| explain(err, "read the run history", Some(id), "reports:read"))?;
    match output {
        OutputFormat::Json if paged => {
            let next = if runs.len() > limit as usize {
                runs.truncate(limit as usize);
                runs.last().map(|r| r.id.to_string())
            } else {
                None
            };
            println!(
                "{}",
                serde_json::to_string_pretty(&ui::PagedList::new(&runs, next.as_deref()))?
            );
        }
        OutputFormat::Json => println!("{}", serde_json::to_string_pretty(&runs)?),
        OutputFormat::Table => print!("{}", render_runs(&runs)),
    }
    Ok(())
}

/// A 403 on the report routes means the token lacks the scope, the
/// credential is an OAuth sign-in (which holds no report scope), or a
/// non-admin asked for `--scope all`. A 404 on one report also hides a
/// report the caller may not edit. The generic hints (sign in again,
/// team/source access) would mislead, so both errors are replaced, and a
/// missing scope's message too, since the advice here says it. `action`
/// completes "Failed to ...", and `report` is None for the list.
fn explain(
    err: logchef_core::Error,
    action: &str,
    report: Option<i64>,
    scope: &str,
) -> anyhow::Error {
    let scope_denied = err.is_scope_denied();
    match (err, report) {
        (
            logchef_core::Error::Api {
                status: Some(403),
                message,
                error_type,
                ..
            },
            _,
        ) => {
            let admin = if report.is_none() {
                " `--scope all` also needs a global admin."
            } else {
                ""
            };
            let reason = if scope_denied {
                ".".to_owned()
            } else {
                format!(": {message}")
            };
            anyhow::Error::new(
                ui::PlainApiError::new(
                    Some(403),
                    format!(
                        "The server refused to {action}{reason}\n\
                         It needs an API token with the {scope} scope (or *). A `logchef auth` sign-in \
                         cannot reach reports. Create one under {API_TOKENS_PAGE}, then pass it with \
                         --token or LOGCHEF_AUTH_TOKEN.{admin}"
                    ),
                    error_type,
                )
                .preserve_v1_as_local(),
            )
        }
        (
            logchef_core::Error::Api {
                status: Some(404),
                error_type,
                ..
            },
            Some(id),
        ) => anyhow::Error::new(
            ui::PlainApiError::new(
                Some(404),
                format!(
                    "Report {id} was not found, or you are not its owner or a global admin. \
                     Only they read its runs or start one. List yours with `logchef reports list`."
                ),
                error_type,
            )
            .preserve_v1_as_local(),
        ),
        (other, _) => anyhow::Error::new(other).context(format!("Failed to {action}")),
    }
}

fn render_reports(reports: &[Report]) -> String {
    if reports.is_empty() {
        return "No reports found.\n".to_owned();
    }
    let mut out = format!(
        "{:<6} {:<28} {:<24} {:<36} {:<18} {:<30} OWNER\n{}\n",
        "ID",
        "NAME",
        "SOURCE",
        "SCHEDULE",
        "NEXT RUN (UTC)",
        "LAST RUN",
        "-".repeat(160)
    );
    for r in reports {
        let next = match (&r.next_run_at, r.state.as_str()) {
            (Some(at), _) => minute(at),
            (None, "paused") => format!("paused ({})", r.pause_reason),
            (None, _) => "-".to_owned(),
        };
        let last = r
            .last_run
            .as_ref()
            .map(|run| match run.reason.as_str() {
                "" => run.status.clone(),
                reason => format!("{}/{reason}", run.status),
            })
            .unwrap_or_else(|| "-".to_owned());
        let owner = r
            .owner
            .as_ref()
            .map(|o| {
                if o.name.is_empty() {
                    o.email.clone()
                } else {
                    o.name.clone()
                }
            })
            .unwrap_or_else(|| "no owner".to_owned());
        out.push_str(&format!(
            "{:<6} {:<28} {:<24} {:<36} {:<18} {:<30} {}\n",
            r.id,
            ui::truncate(&r.name, 28),
            ui::truncate(&r.source.name, 24),
            ui::truncate(&format!("{} {}", schedule(&r.schedule), r.timezone), 36),
            next,
            ui::truncate(&last, 30),
            owner,
        ));
    }
    out.push_str(&format!("\n{} reports\n", reports.len()));
    out
}

fn render_runs(runs: &[ReportRun]) -> String {
    if runs.is_empty() {
        return "No runs yet.\n".to_owned();
    }
    let mut out = format!(
        "{:<8} {:<18} {:<9} {:<12} {:<22} {:<12} DELIVERIES\n{}\n",
        "ID",
        "STARTED (UTC)",
        "TRIGGER",
        "STATUS",
        "REASON",
        "PANELS",
        "-".repeat(100)
    );
    for run in runs {
        let panels_ok = run
            .panels
            .iter()
            .filter(|p| matches!(p.status.as_str(), "ok" | "empty"))
            .count();
        let sent = run.deliveries.iter().filter(|d| d.status == "sent").count();
        let panels = format!("{panels_ok}/{} ok", run.panels.len());
        let deliveries = format!("{sent}/{} sent", run.deliveries.len());
        let reason = if run.reason.is_empty() {
            "-"
        } else {
            &run.reason
        };
        out.push_str(&format!(
            "{:<8} {:<18} {:<9} {:<12} {:<22} {:<12} {deliveries}\n",
            run.id,
            minute(&run.started_at),
            run.trigger,
            run.status,
            ui::truncate(reason, 22),
            panels,
        ));
    }
    out
}

fn minute(at: &DateTime<Utc>) -> String {
    at.format("%Y-%m-%d %H:%M").to_string()
}

/// The schedule in the words of the web editor's presets, without the
/// timezone.
fn schedule(s: &ReportSchedule) -> String {
    const DAYS: [&str; 7] = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
    let at = format!("{:02}:{:02}", s.hour.unwrap_or(0), s.minute);
    match s.frequency.as_str() {
        "hourly" => format!("hourly at :{:02}", s.minute),
        "daily" => format!("daily {at}"),
        "weekly" if s.weekdays == [1, 2, 3, 4, 5] => format!("weekdays {at}"),
        "weekly" => {
            let days: Vec<&str> = s
                .weekdays
                .iter()
                .filter_map(|d| DAYS.get(*d as usize).copied())
                .collect();
            format!("weekly {} {at}", days.join(","))
        }
        "monthly" => format!("monthly day {} {at}", s.day_of_month.unwrap_or(1)),
        other => other.to_owned(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn schedule_of(value: serde_json::Value) -> String {
        schedule(&serde_json::from_value(value).expect("parse schedule"))
    }

    #[test]
    fn schedules_read_as_the_editor_presets() {
        assert_eq!(
            schedule_of(serde_json::json!({"frequency": "hourly", "minute": 5})),
            "hourly at :05"
        );
        assert_eq!(
            schedule_of(serde_json::json!({"frequency": "daily", "minute": 0, "hour": 9})),
            "daily 09:00"
        );
        assert_eq!(
            schedule_of(
                serde_json::json!({"frequency": "weekly", "minute": 30, "hour": 8, "weekdays": [1, 2, 3, 4, 5]})
            ),
            "weekdays 08:30"
        );
        assert_eq!(
            schedule_of(
                serde_json::json!({"frequency": "weekly", "minute": 0, "hour": 18, "weekdays": [5, 0]})
            ),
            "weekly Fri,Sun 18:00"
        );
        assert_eq!(
            schedule_of(
                serde_json::json!({"frequency": "monthly", "minute": 0, "hour": 6, "day_of_month": 1})
            ),
            "monthly day 1 06:00"
        );
    }

    #[test]
    fn a_403_names_the_scope_the_command_needs() {
        for (scope, report) in [("reports:read", None), ("reports:write", Some(4))] {
            let err = explain(
                logchef_core::Error::api(Some(403), "API token does not have the required scope"),
                "start the run",
                report,
                scope,
            );
            let text = format!("{err:#}");
            assert!(text.contains(scope), "{text}");
            assert!(text.contains("logchef auth"), "{text}");
            assert!(text.contains("does not have the required scope"), "{text}");
            assert_eq!(crate::ui::hint_for_error(&err), None, "{text}");
        }
    }

    #[test]
    fn a_404_on_one_report_says_who_may_see_it() {
        let err = explain(
            logchef_core::Error::api(Some(404), "Report not found"),
            "read the run history",
            Some(4),
            "reports:read",
        );
        let text = format!("{err:#}");
        assert!(
            text.contains("Report 4") && text.contains("owner"),
            "{text}"
        );
        assert_eq!(crate::ui::hint_for_error(&err), None, "{text}");
    }

    #[test]
    fn other_errors_keep_their_cause() {
        let err = explain(
            logchef_core::Error::api(Some(409), "A run of this report is in flight"),
            "start the run",
            Some(4),
            "reports:write",
        );
        assert!(format!("{err:#}").contains("in flight"));
    }
}
