use chrono::{DateTime, TimeZone, Utc};
use logchef_core::api::{
    Alert, AlertHistoryEntry, AlertInstance, AlertTestResult, BacktestPoint, BacktestResult,
};
use std::collections::BTreeMap;
use std::fmt::Display;

use crate::ui;

/// The most episodes the text output lists.
const MAX_LISTED_EPISODES: usize = 20;

/// How the text output writes an instant: the wall-clock form `--from` and
/// `--to` read, so an episode can be replayed as given.
const WALL_CLOCK: &str = "%Y-%m-%d %H:%M:%S";

/// What the backtest table needs from the request: the server echoes neither.
pub(super) struct RuleShape {
    pub(super) lookback_seconds: Option<i64>,
    /// A `lt` or `lte` rule breaches on its lowest value.
    pub(super) lowest_matters: bool,
}

pub(super) fn render_alerts(alerts: &[Alert]) -> String {
    if alerts.is_empty() {
        return "No alert rules found.\n".to_owned();
    }
    let mut out = format!(
        "{:<6} {:<30} {:<9} {:<34} {:<7} {:<30} SOURCE\n{}\n",
        "ID",
        "NAME",
        "SEVERITY",
        "STATE",
        "ACTIVE",
        "THRESHOLD",
        "-".repeat(126)
    );
    for alert in alerts {
        let state = match &alert.instance_counts {
            Some(c) => format!(
                "{} ({} firing, {} no data, {} ok)",
                alert.last_state, c.firing, c.no_data, c.ok
            ),
            None => alert.last_state.clone(),
        };
        let threshold = format!(
            "{} {} over {} every {}",
            operator(&alert.threshold_operator),
            alert.threshold_value,
            duration(alert.lookback_seconds),
            duration(alert.frequency_seconds)
        );
        out.push_str(&format!(
            "{:<6} {:<30} {:<9} {:<34} {:<7} {:<30} {}\n",
            alert.id,
            ui::truncate(&alert.name, 30),
            alert.severity,
            ui::truncate(&state, 34),
            yes_no(alert.is_active),
            threshold,
            alert.source_id
        ));
    }
    out
}

pub(super) fn render_alert_detail<Z>(alert: &Alert, zone: &Z) -> String
where
    Z: TimeZone + Display,
    Z::Offset: Display,
{
    let local = |t: DateTime<Utc>| format!("{} {zone}", t.with_timezone(zone).format(WALL_CLOCK));
    let state = match &alert.instance_counts {
        Some(c) => format!(
            "{} ({} firing, {} no data, {} ok)",
            alert.last_state, c.firing, c.no_data, c.ok
        ),
        None => alert.last_state.clone(),
    };
    let id_text = if alert.id == 0 {
        "(unsaved)".to_owned()
    } else {
        alert.id.to_string()
    };
    let mut out = format!(
        "ID:               {}\n\
         Name:             {}\n\
         Source:           {}\n\
         Severity:         {}\n\
         Active:           {}\n\
         State:            {}\n\
         Threshold:        {} {} over {} every {}\n",
        id_text,
        alert.name,
        alert.source_id,
        alert.severity,
        yes_no(alert.is_active),
        state,
        operator(&alert.threshold_operator),
        alert.threshold_value,
        duration(alert.lookback_seconds),
        duration(alert.frequency_seconds),
    );
    if !alert.description.is_empty() {
        out.push_str(&format!("Description:      {}\n", alert.description));
    }
    if !alert.query_language.is_empty() {
        out.push_str(&format!("Query language:   {}\n", alert.query_language));
    }
    if !alert.editor_mode.is_empty() {
        out.push_str(&format!("Editor mode:      {}\n", alert.editor_mode));
    }
    if !alert.query.is_empty() {
        out.push_str(&format!("Query:            {}\n", alert.query));
    }
    if !alert.condition_json.is_empty() {
        out.push_str(&format!("Condition:        {}\n", alert.condition_json));
    }
    if !alert.group_by.is_empty() {
        out.push_str(&format!(
            "Group by:         {}\n",
            alert.group_by.join(", ")
        ));
    }
    if !alert.no_data_policy.is_empty() {
        out.push_str(&format!("No-data policy:   {}\n", alert.no_data_policy));
    }
    out.push_str(&format!(
        "Notify resolve:   {}\n",
        yes_no(alert.notify_on_resolve)
    ));
    if !alert.destination_ids.is_empty() {
        let ids: Vec<String> = alert.destination_ids.iter().map(i64::to_string).collect();
        out.push_str(&format!("Destinations:     {}\n", ids.join(", ")));
    }
    if !alert.generator_url.is_empty() {
        out.push_str(&format!("Generator URL:    {}\n", alert.generator_url));
    }
    if !alert.labels.is_empty() {
        out.push_str(&format!("Labels:           {}\n", group(&alert.labels)));
    }
    if !alert.annotations.is_empty() {
        out.push_str(&format!(
            "Annotations:      {}\n",
            group(&alert.annotations)
        ));
    }
    if let Some(created_by) = alert.created_by {
        out.push_str(&format!("Created by:       {created_by}\n"));
    }
    if let Some(last_eval) = alert.last_evaluated_at {
        out.push_str(&format!("Last evaluated:   {}\n", local(last_eval)));
    }
    if let Some(last_trig) = alert.last_triggered_at {
        out.push_str(&format!("Last triggered:   {}\n", local(last_trig)));
    }
    out
}

pub(super) fn render_history<Z>(entries: &[AlertHistoryEntry], zone: &Z) -> String
where
    Z: TimeZone + Display,
    Z::Offset: Display,
{
    if entries.is_empty() {
        return "No alert history found.\n".to_owned();
    }
    let local = |t: DateTime<Utc>| t.with_timezone(zone).format(WALL_CLOCK).to_string();
    let mut out = format!(
        "{:<8} {:<10} {:<26} {:<10} {:<20} {:<20} {:<12} MESSAGE\n{}\n",
        "ID",
        "STATUS",
        "GROUP",
        "VALUE",
        format!("TRIGGERED ({zone})"),
        "RESOLVED",
        "DELIVERIES",
        "-".repeat(130)
    );
    for entry in entries {
        let grp = if entry.group.is_empty() && entry.group_key.is_empty() {
            "(all)".to_owned()
        } else if !entry.group.is_empty() {
            group(&entry.group)
        } else {
            entry.group_key.clone()
        };
        let value = entry.value.map_or("-".to_owned(), |v| v.to_string());
        let resolved = entry.resolved_at.map_or_else(|| "-".to_owned(), local);
        let deliveries = if entry.deliveries.is_empty() {
            "-".to_owned()
        } else {
            let sent = entry
                .deliveries
                .iter()
                .filter(|d| d.status == "sent")
                .count();
            format!("{sent}/{} sent", entry.deliveries.len())
        };
        let message = if entry.message.is_empty() {
            "-"
        } else {
            entry.message.as_str()
        };
        out.push_str(&format!(
            "{:<8} {:<10} {:<26} {:<10} {:<20} {:<20} {:<12} {}\n",
            entry.id,
            entry.status,
            ui::truncate(&grp, 26),
            value,
            local(entry.triggered_at),
            resolved,
            deliveries,
            ui::truncate(message, 40),
        ));
    }
    out
}

pub(super) fn render_instances<Z>(instances: &[AlertInstance], zone: &Z) -> String
where
    Z: TimeZone + Display,
    Z::Offset: Display,
{
    if instances.is_empty() {
        return "No alert instances found.\n".to_owned();
    }
    let local = |t: DateTime<Utc>| t.with_timezone(zone).format(WALL_CLOCK).to_string();
    let mut out = format!(
        "{:<10} {:<30} {:<24} {:<12} {:<20} LAST SEEN ({zone})\n{}\n",
        "STATE",
        "GROUP",
        "GROUP KEY",
        "VALUE",
        "SINCE",
        "-".repeat(120)
    );
    for inst in instances {
        let grp = group(&inst.group);
        let key = if inst.group_key.is_empty() {
            "-"
        } else {
            inst.group_key.as_str()
        };
        let value = inst.value.map_or("-".to_owned(), |v| v.to_string());
        let last_seen = inst.last_seen_at.map_or_else(|| "-".to_owned(), local);
        out.push_str(&format!(
            "{:<10} {:<30} {:<24} {:<12} {:<20} {}\n",
            inst.state,
            ui::truncate(&grp, 30),
            ui::truncate(key, 24),
            value,
            local(inst.state_since),
            last_seen,
        ));
    }
    out
}

pub(super) fn render_test(result: &AlertTestResult) -> String {
    let mut out = format!(
        "Value:          {}\nThreshold met:  {}\nNo data:        {}\nRows:           {}\nExecution:      {} ms\n",
        result.value,
        yes_no(result.threshold_met),
        yes_no(result.no_data),
        result.rows_returned,
        result.execution_time_ms
    );
    if result.samples.is_empty() {
        return out;
    }
    out.push_str(&format!(
        "\nSamples ({} of {} groups):\n{:<50} {:<14} MET\n{}\n",
        result.samples.len(),
        result.groups_total.max(result.samples.len() as i64),
        "GROUP",
        "VALUE",
        "-".repeat(70)
    ));
    for sample in &result.samples {
        out.push_str(&format!(
            "{:<50} {:<14} {}\n",
            ui::truncate(&group(&sample.group), 50),
            sample.value,
            yes_no(sample.threshold_met)
        ));
    }
    out
}

/// Renders the replay with its instants in `zone`, the zone `--from` and
/// `--to` are read in.
pub(super) fn render_backtest<Z>(result: &BacktestResult, rule: &RuleShape, zone: &Z) -> String
where
    Z: TimeZone + Display,
    Z::Offset: Display,
{
    let local = |t: DateTime<Utc>| t.with_timezone(zone).format(WALL_CLOCK).to_string();
    let summary = &result.summary;
    let lookback = rule
        .lookback_seconds
        .map_or(String::new(), |s| format!(" (lookback {})", duration(s)));
    let whole_result = match summary.empty_result_episodes {
        0 => String::new(),
        n => format!(" ({n} whole-result no-data episodes, not in the groups table)"),
    };
    let mut out = format!(
        "Range:            {} to {} {zone}\n\
         Evaluated {} times, every {}{lookback}: coverage {} of the range\n\
         Episodes:         {}{whole_result}\n\
         Notifications:    {}\n\
         Firing time:      {}\n\
         Breaching evals:  {}\n\
         No-data evals:    {}\n\
         Errors:           {}\n\
         Partial:          {}\n",
        local(result.start),
        local(result.end),
        result.evaluations,
        duration(result.step_seconds),
        percent(result.coverage),
        summary.episodes,
        summary.notifications,
        duration(summary.firing_seconds),
        summary.breaching_evaluations,
        summary.no_data_evaluations,
        summary.errors,
        if result.partial {
            "yes, the server stopped the replay at its deadline"
        } else {
            "no"
        },
    );
    if let Some(error) = &result.first_error {
        out.push_str(&format!("First error:      {error}\n"));
    }
    let episodes = episodes(&result.series);
    if !episodes.is_empty() {
        out.push_str(&format!("\nFiring or no-data episodes ({zone}):\n"));
        for episode in episodes.iter().take(MAX_LISTED_EPISODES) {
            let end = episode
                .end
                .map_or("ongoing at the end of the range".to_owned(), local);
            out.push_str(&format!("{} to {end}\n", local(episode.start)));
        }
        if episodes.len() > MAX_LISTED_EPISODES {
            out.push_str(&format!(
                "... and {} more\n",
                episodes.len() - MAX_LISTED_EPISODES
            ));
        }
    }
    if result.groups.is_empty() {
        return out;
    }
    let omitted = match result.groups_omitted {
        0 => String::new(),
        n => format!(", {n} more not listed"),
    };
    // An older server sends no min_value; its table keeps MAX.
    let lowest = rule.lowest_matters && result.groups.iter().any(|g| g.min_value.is_some());
    out.push_str(&format!(
        "\nTop groups ({}{omitted}):\n{:<50} {:<9} {:<10} {}\n{}\n",
        result.groups.len(),
        "GROUP",
        "EPISODES",
        "BREACHING",
        if lowest { "MIN" } else { "MAX" },
        "-".repeat(80)
    ));
    for g in &result.groups {
        let value = if lowest { g.min_value } else { g.max_value };
        out.push_str(&format!(
            "{:<50} {:<9} {:<10} {}\n",
            ui::truncate(&group(&g.group), 50),
            g.episodes,
            g.breaching_evaluations,
            value.map_or("-".to_owned(), |v| v.to_string())
        ));
    }
    out
}

/// A run of firing or no-data evaluations, from its first one to the first
/// later `ok` one. An error evaluation keeps the states it found, so it
/// neither starts nor ends a run. `end` is None for a run the range ends.
struct Episode {
    start: DateTime<Utc>,
    end: Option<DateTime<Utc>>,
}

fn episodes(series: &[BacktestPoint]) -> Vec<Episode> {
    let mut episodes: Vec<Episode> = Vec::new();
    for point in series {
        let open = episodes.last_mut().filter(|e| e.end.is_none());
        match (point.status.as_str(), open) {
            ("firing" | "no_data", None) => episodes.push(Episode {
                start: point.t,
                end: None,
            }),
            ("ok", Some(episode)) => episode.end = Some(point.t),
            _ => {}
        }
    }
    episodes
}

/// A 0 to 1 share as a whole percent. Only full coverage displays as 100%.
pub(super) fn percent(share: f64) -> String {
    let percent = format!("{:.0}%", share * 100.0);
    if share < 1.0 && percent == "100%" {
        return "<100%".into();
    }
    percent
}

fn group(labels: &BTreeMap<String, String>) -> String {
    if labels.is_empty() {
        return "(all)".to_owned();
    }
    labels
        .iter()
        .map(|(k, v)| format!("{k}={v}"))
        .collect::<Vec<_>>()
        .join(", ")
}

fn operator(op: &str) -> &str {
    match op {
        "gt" => ">",
        "gte" => ">=",
        "lt" => "<",
        "lte" => "<=",
        "eq" => "=",
        "neq" => "!=",
        other => other,
    }
}

pub(super) fn yes_no(value: bool) -> &'static str {
    if value { "yes" } else { "no" }
}

/// `90` → `1m30s`, `3600` → `1h`, `0` → `0s`.
pub(super) fn duration(seconds: i64) -> String {
    let (d, h, m, s) = (
        seconds / 86_400,
        seconds % 86_400 / 3600,
        seconds % 3600 / 60,
        seconds % 60,
    );
    let out: String = [(d, "d"), (h, "h"), (m, "m"), (s, "s")]
        .iter()
        .filter(|(n, _)| *n > 0)
        .map(|(n, unit)| format!("{n}{unit}"))
        .collect();
    if out.is_empty() { "0s".to_owned() } else { out }
}
