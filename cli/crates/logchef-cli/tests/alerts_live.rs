//! End-to-end alert rule and silence write test against a real Logchef server.
//! Skipped unless these environment variables are set:
//!
//! - `LOGCHEF_TEST_SERVER`: the server URL (e.g. `http://localhost:5125`)
//! - `LOGCHEF_TEST_TOKEN`: an API token with `alerts:read` and `alerts:write`
//! - `LOGCHEF_TEST_SOURCE`: a numeric source ID visible to the token
//!
//! Run against `just dev-setup` + `just run-backend` + `just dev-seed`.
#![cfg(target_os = "linux")]

mod common;

use common::*;
use serde_json::{Value, json};

struct Live {
    url: String,
    token: String,
    source: String,
}

fn live() -> Option<Live> {
    let get = |k: &str| std::env::var(k).ok().filter(|v| !v.is_empty());
    Some(Live {
        url: get("LOGCHEF_TEST_SERVER")?
            .trim_end_matches('/')
            .to_string(),
        token: get("LOGCHEF_TEST_TOKEN")?,
        source: get("LOGCHEF_TEST_SOURCE")?,
    })
}

fn run_json(home: &TestHome, args: &[&str], stdin_body: Option<&str>) -> Value {
    let mut cmd = home.logchef();
    cmd.args(args);
    let out = match stdin_body {
        Some(body) => run_with_stdin(cmd, body),
        None => run(cmd),
    };
    assert_success(&out);
    serde_json::from_str(&stdout(&out)).unwrap()
}

#[test]
fn live_alert_and_silence_write_lifecycle() {
    let Some(live) = live() else {
        eprintln!(
            "skipping: LOGCHEF_TEST_SERVER, LOGCHEF_TEST_TOKEN and LOGCHEF_TEST_SOURCE are not set"
        );
        return;
    };
    let home = TestHome::new("alerts-live");
    home.write_config(&config_with(&live.url, json!({"token": live.token})));

    let unique = format!("cli-live-test-{}", std::process::id());
    let rule = json!({
        "name": unique,
        "query_language": "logchefql",
        "query": "level=\"error\" | count() as value",
        "lookback_seconds": 300,
        "frequency_seconds": 60,
        "threshold_operator": "gt",
        "threshold_value": 1000,
        "severity": "info"
    });

    // Create (paused by default)
    let created = run_json(
        &home,
        &[
            "alerts",
            "create",
            "-f",
            "-",
            "-S",
            &live.source,
            "--output",
            "json",
        ],
        Some(&rule.to_string()),
    );
    assert_eq!(created["action"], "created");
    assert_eq!(created["saved"], true);
    assert_eq!(created["alert"]["is_active"], false);
    let alert_id = created["id"].as_i64().unwrap().to_string();

    // Get
    let fetched = run_json(
        &home,
        &["alerts", "get", &alert_id, "--output", "json"],
        None,
    );
    assert_eq!(fetched["name"], unique);

    // Update
    let updated = run_json(
        &home,
        &["alerts", "update", &alert_id, "-f", "-", "--output", "json"],
        Some(r#"{"threshold_value": 2000}"#),
    );
    assert_eq!(updated["action"], "updated");
    assert_eq!(updated["alert"]["threshold_value"], 2000.0);

    // Pause and resume
    let paused = run_json(
        &home,
        &["alerts", "pause", &alert_id, "--output", "json"],
        None,
    );
    assert_eq!(paused["action"], "paused");
    assert_eq!(paused["alert"]["is_active"], false);

    let resumed = run_json(
        &home,
        &["alerts", "resume", &alert_id, "--output", "json"],
        None,
    );
    assert_eq!(resumed["action"], "resumed");
    assert_eq!(resumed["alert"]["is_active"], true);

    // Silence create and delete
    let starts = chrono::Utc::now() + chrono::Duration::hours(1);
    let ends = starts + chrono::Duration::hours(1);
    let silence = json!({
        "alert_id": created["id"],
        "matchers": {},
        "comment": "cli live test",
        "schedule_kind": "once",
        "starts_at": starts.to_rfc3339(),
        "ends_at": ends.to_rfc3339()
    });
    let created_silence = run_json(
        &home,
        &[
            "silences",
            "create",
            "-f",
            "-",
            "-S",
            &live.source,
            "--output",
            "json",
        ],
        Some(&silence.to_string()),
    );
    assert_eq!(created_silence["action"], "created");
    let silence_id = created_silence["id"].as_i64().unwrap().to_string();

    let deleted_silence = run_json(
        &home,
        &[
            "silences",
            "delete",
            &silence_id,
            "--yes",
            "--output",
            "json",
        ],
        None,
    );
    assert_eq!(deleted_silence["action"], "deleted");

    // Delete alert rule
    let deleted = run_json(
        &home,
        &["alerts", "delete", &alert_id, "--yes", "--output", "json"],
        None,
    );
    assert_eq!(deleted["action"], "deleted");
}
