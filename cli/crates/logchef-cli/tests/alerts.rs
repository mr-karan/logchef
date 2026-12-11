//! `logchef alerts`, `silences` and `destinations` through the real binary
//! against the in-test server. Linux only: the tests place the config under
//! `$HOME/.config/logchef`.
#![cfg(target_os = "linux")]

mod common;

use common::*;
use serde_json::{Value, json};

/// Signed in with an API token, in UTC so output does not follow the host's
/// zone.
fn signed_in(name: &str, server: &FakeServer) -> TestHome {
    signed_in_at(name, server, "UTC")
}

fn signed_in_at(name: &str, server: &FakeServer, timezone: &str) -> TestHome {
    let home = TestHome::new(name);
    let mut config = config_with(&server.url, json!({"token": PAT}));
    config["contexts"]["test"]["defaults"]["timezone"] = json!(timezone);
    home.write_config(&config);
    home
}

fn logchef(home: &TestHome, args: &[&str]) -> std::process::Output {
    let mut cmd = home.logchef();
    cmd.args(args);
    run(cmd)
}

fn alert() -> Value {
    json!({
        "id": 4, "source_id": 2, "name": "5xx burst", "query_language": "logchefql",
        "editor_mode": "condition", "query": "", "condition_json": "status>=500",
        "lookback_seconds": 300, "threshold_operator": "gt", "threshold_value": 10,
        "frequency_seconds": 60, "severity": "critical", "destination_ids": [3],
        "group_by": ["service"], "no_data_policy": "ok", "notify_on_resolve": true,
        "is_active": true, "last_state": "firing", "created_at": "2026-11-01T00:00:00Z",
        "updated_at": "2026-11-01T00:00:00Z",
        "instance_counts": {"firing": 1, "no_data": 0, "ok": 3}
    })
}

#[test]
fn alerts_list_prints_every_rule_as_a_table_and_as_raw_json() {
    let server = FakeServer::start(false);
    server.stub("GET", "/api/v1/alerts", Stub::data(json!([alert()])));
    let home = signed_in("alerts-list", &server);

    let out = logchef(&home, &["alerts", "list"]);
    assert_success(&out);
    let text = stdout(&out);
    let row = text.lines().nth(2).unwrap();
    for cell in [
        "5xx burst",
        "critical",
        "firing (1 firing, 0 no data, 3 ok)",
        "yes",
        "> 10 over 5m every 1m",
    ] {
        assert!(row.contains(cell), "{cell}: {text}");
    }
    assert_eq!(
        server.requests_to("GET", "/api/v1/alerts")[0].path,
        "/api/v1/alerts"
    );

    let out = logchef(&home, &["alerts", "list", "--output", "json"]);
    assert_success(&out);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(printed, json!([alert()]));
}

#[test]
fn alerts_list_resolves_a_source_name_within_the_team() {
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/teams/1/sources",
        Stub::data(json!([{"id": 2, "name": "app-logs"}])),
    );
    server.stub("GET", "/api/v1/alerts", Stub::data(json!([])));
    let home = signed_in("alerts-list-source", &server);
    let out = logchef(&home, &["alerts", "list", "-t", "1", "-S", "app-logs"]);
    assert_success(&out);
    assert_eq!(stdout(&out), "No alert rules found.\n");
    assert_eq!(
        server.requests_to("GET", "/api/v1/alerts")[0].path,
        "/api/v1/alerts?source_id=2"
    );
}

fn rule() -> Value {
    json!({
        "query_language": "logchefql", "editor_mode": "condition",
        "condition_json": "status>=500", "lookback_seconds": 300,
        "threshold_operator": "gt", "threshold_value": 10, "group_by": ["service"]
    })
}

fn test_result() -> Value {
    json!({
        "value": 12, "threshold_met": true, "execution_time_ms": 8, "rows_returned": 2,
        "warnings": ["2 groups have no data"], "groups_total": 2, "no_data": false,
        "samples": [
            {"group": {"service": "api"}, "value": 12, "threshold_met": true},
            {"group": {"service": "web"}, "value": 3.5, "threshold_met": false}
        ]
    })
}

#[test]
fn alerts_test_posts_the_file_with_the_source_and_prints_the_samples() {
    let server = FakeServer::start(false);
    server.stub("POST", "/api/v1/alerts/test", Stub::data(test_result()));
    let home = signed_in("alerts-test", &server);
    let file = home.root.join("rule.json");
    std::fs::write(&file, rule().to_string()).unwrap();

    let out = logchef(
        &home,
        &["alerts", "test", "-f", file.to_str().unwrap(), "-S", "2"],
    );
    assert_success(&out);
    let mut sent = rule();
    sent["source_id"] = 2.into();
    assert_eq!(
        server.requests_to("POST", "/api/v1/alerts/test")[0].json(),
        sent
    );
    let text = stdout(&out);
    for line in [
        "Value:          12",
        "Threshold met:  yes",
        "No data:        no",
        "Rows:           2",
        "Execution:      8 ms",
        "Samples (2 of 2 groups):",
    ] {
        assert!(text.contains(line), "{line}: {text}");
    }
    let rows: Vec<Vec<&str>> = text
        .lines()
        .skip_while(|l| !l.starts_with("---"))
        .skip(1)
        .map(|l| l.split_whitespace().collect())
        .collect();
    assert_eq!(
        rows,
        [
            vec!["service=api", "12", "yes"],
            vec!["service=web", "3.5", "no"]
        ]
    );
    assert_eq!(stderr(&out), "Warning: 2 groups have no data\n");
}

#[test]
fn alerts_test_reads_stdin_and_keeps_the_request_source() {
    let server = FakeServer::start(false);
    server.stub("POST", "/api/v1/alerts/test", Stub::data(test_result()));
    let home = signed_in("alerts-test-stdin", &server);
    let mut request = rule();
    request["source_id"] = 7.into();
    let mut cmd = home.logchef();
    cmd.args(["alerts", "test", "-f", "-", "-S", "2", "--output", "json"]);
    let out = run_with_stdin(cmd, &request.to_string());
    assert_success(&out);
    assert_eq!(
        server.requests_to("POST", "/api/v1/alerts/test")[0].json(),
        request
    );
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(printed, test_result());
}

#[test]
fn alerts_test_without_a_source_names_the_fix_and_sends_nothing() {
    let server = FakeServer::start(false);
    let home = signed_in("alerts-test-nosource", &server);
    let mut cmd = home.logchef();
    cmd.args(["alerts", "test", "-f", "-"]);
    let out = run_with_stdin(cmd, &rule().to_string());
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("pass -S <source>"),
        "{}",
        stderr(&out)
    );
    assert!(server.requests_to("POST", "/api/v1/alerts/test").is_empty());
}

#[test]
fn alerts_test_surfaces_the_server_validation_message() {
    let server = FakeServer::start(false);
    server.stub(
        "POST",
        "/api/v1/alerts/test",
        Stub::json(
            400,
            json!({"status": "error", "message": "threshold_operator must be one of gt, gte, lt, lte, eq, neq", "error_type": "ValidationError"}),
        ),
    );
    let home = signed_in("alerts-test-invalid", &server);
    let mut cmd = home.logchef();
    cmd.args(["alerts", "test", "-f", "-", "-S", "2"]);
    let out = run_with_stdin(cmd, &rule().to_string());
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("threshold_operator must be one of"),
        "{}",
        stderr(&out)
    );
}

fn backtest_result() -> Value {
    json!({
        "start": "2026-11-24T10:00:00Z", "end": "2026-11-25T10:00:00Z", "step_seconds": 300,
        "evaluations": 120, "coverage": 0.5, "partial": false,
        "summary": {"episodes": 2, "firing_seconds": 5400, "breaching_evaluations": 18,
                    "notifications": 4, "no_data_evaluations": 0, "errors": 1},
        "series": [{"t": "2026-11-24T10:00:00Z", "status": "ok", "value": null, "firing_groups": 0}],
        "groups": [{"group": {"service": "api"}, "episodes": 2, "breaching_evaluations": 18,
                    "max_value": 40}],
        "groups_omitted": 3, "first_error": "query timed out"
    })
}

#[test]
fn alerts_backtest_sets_the_range_and_frequency_and_prints_the_summary() {
    let server = FakeServer::start(false);
    server.stub(
        "POST",
        "/api/v1/alerts/backtest",
        Stub::data(backtest_result()),
    );
    let home = signed_in("alerts-backtest", &server);
    let mut request = rule();
    request["source_id"] = 2.into();
    request["range_seconds"] = 3600.into();
    let mut cmd = home.logchef();
    cmd.args([
        "alerts",
        "backtest",
        "-f",
        "-",
        "--range",
        "24h",
        "--frequency",
        "300",
    ]);
    let out = run_with_stdin(cmd, &request.to_string());
    assert_success(&out);
    request["range_seconds"] = 86400.into();
    request["frequency_seconds"] = 300.into();
    assert_eq!(
        server.requests_to("POST", "/api/v1/alerts/backtest")[0].json(),
        request
    );
    let text = stdout(&out);
    for line in [
        "Range:            2026-11-24 10:00:00 to 2026-11-25 10:00:00 UTC",
        "Evaluated 120 times, every 5m (lookback 5m): coverage 50% of the range",
        "Episodes:         2",
        "Notifications:    4",
        "Firing time:      1h30m",
        "Breaching evals:  18",
        "Errors:           1",
        "Partial:          no",
        "First error:      query timed out",
        "Top groups (1, 3 more not listed):",
    ] {
        assert!(text.contains(line), "{line}: {text}");
    }
    let last: Vec<&str> = text.lines().last().unwrap().split_whitespace().collect();
    assert_eq!(last, ["service=api", "2", "18", "40"]);
}

#[test]
fn alerts_backtest_surfaces_a_backtest_already_running() {
    let server = FakeServer::start(false);
    server.stub(
        "POST",
        "/api/v1/alerts/backtest",
        Stub::json(
            429,
            json!({"status": "error", "message": "A backtest is already running", "error_type": "RateLimitError"}),
        ),
    );
    let home = signed_in("alerts-backtest-busy", &server);
    let mut cmd = home.logchef();
    cmd.args(["alerts", "backtest", "-f", "-", "-S", "2"]);
    let out = run_with_stdin(cmd, &rule().to_string());
    assert!(!out.status.success());
    let err = stderr(&out);
    assert!(err.contains("Failed to backtest the alert rule"), "{err}");
    assert!(err.contains("A backtest is already running"), "{err}");
}

fn silences() -> Value {
    json!([
        {"id": 1, "source_id": 2, "matchers": {}, "comment": "maintenance window",
         "schedule_kind": "once", "starts_at": "2026-11-25T08:00:00Z",
         "ends_at": "2026-11-25T10:00:00Z", "created_at": "2026-11-01T00:00:00Z",
         "updated_at": "2026-11-01T00:00:00Z", "active": true},
        {"id": 2, "source_id": 2, "alert_id": 4, "matchers": {"service": "api"},
         "comment": "nightly deploys",
         "schedule_kind": "weekly", "weekly": {"weekdays": [1, 2, 3, 4, 5], "start": "22:00",
         "duration_minutes": 60, "timezone": "Asia/Kolkata"},
         "created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-01T00:00:00Z",
         "active": false}
    ])
}

#[test]
fn silences_list_prints_the_schedules_of_a_source() {
    let server = FakeServer::start(false);
    server.stub("GET", "/api/v1/alert-silences", Stub::data(silences()));
    let home = signed_in("silences-list", &server);

    let out = logchef(&home, &["silences", "list", "-S", "2"]);
    assert_success(&out);
    assert_eq!(
        server.requests_to("GET", "/api/v1/alert-silences")[0].path,
        "/api/v1/alert-silences?source_id=2"
    );
    let text = stdout(&out);
    let rows: Vec<&str> = text.lines().skip(2).collect();
    assert!(
        rows[0].starts_with("1      all rules  (every instance)"),
        "{text}"
    );
    assert!(
        rows[0].contains("once 2026-11-25 08:00 to 2026-11-25 10:00 UTC"),
        "{text}"
    );
    assert!(rows[0].ends_with(" yes     maintenance window"), "{text}");
    assert!(rows[1].ends_with(" no      nightly deploys"), "{text}");
    assert!(
        rows[1].starts_with("2      4          service=api"),
        "{text}"
    );
    assert!(
        rows[1].contains("weekly Mon,Tue,Wed,Thu,Fri 22:00 +60m Asia/Kolkata"),
        "{text}"
    );

    let out = logchef(&home, &["silences", "list", "-S", "2", "--output", "json"]);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(printed, silences());
}

#[test]
fn silences_list_needs_a_source() {
    let server = FakeServer::start(false);
    let home = signed_in("silences-nosource", &server);
    let out = logchef(&home, &["silences", "list"]);
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("Source not specified"),
        "{}",
        stderr(&out)
    );
}

#[test]
fn destinations_list_reads_the_summary_and_the_full_shape() {
    let summary = json!({"id": 3, "name": "oncall", "type": "slack", "scope": "team",
                         "team_id": 2, "is_active": true});
    let full = json!({"id": 5, "name": "pager", "type": "webhook", "scope": "global",
                      "config": {"url": "https://hooks.example.com/x"}, "has_secret": true,
                      "secret_hint": "…abcd", "is_active": false,
                      "created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-01T00:00:00Z"});
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/notification-destinations",
        Stub::data(json!([summary, full])),
    );
    let home = signed_in("destinations-list", &server);

    let out = logchef(&home, &["destinations", "list"]);
    assert_success(&out);
    let rows: Vec<Vec<String>> = stdout(&out)
        .lines()
        .skip(2)
        .map(|l| l.split_whitespace().map(String::from).collect())
        .collect();
    assert_eq!(
        rows,
        [
            ["3", "oncall", "slack", "team", "2", "yes"],
            ["5", "pager", "webhook", "global", "-", "no"]
        ]
    );

    let out = logchef(&home, &["destinations", "list", "--output", "json"]);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(printed, json!([summary, full]));
}

/// Servers up to v2.8.2 send `null` for an empty list.
#[test]
fn alerts_test_and_backtest_read_null_lists_in_text_and_json() {
    let mut test = test_result();
    test["warnings"] = Value::Null;
    test["samples"] = Value::Null;
    let mut backtest = backtest_result();
    backtest["warnings"] = Value::Null;
    backtest["groups"] = Value::Null;
    backtest["series"] = Value::Null;
    let server = FakeServer::start(false);
    server.stub("POST", "/api/v1/alerts/test", Stub::data(test.clone()));
    server.stub(
        "POST",
        "/api/v1/alerts/backtest",
        Stub::data(backtest.clone()),
    );
    let home = signed_in("alerts-null-lists", &server);
    let request = rule().to_string();

    for (command, data, line) in [
        ("test", &test, "Value:          12"),
        ("backtest", &backtest, "Episodes:         2"),
    ] {
        let mut cmd = home.logchef();
        cmd.args(["alerts", command, "-f", "-", "-S", "2"]);
        let out = run_with_stdin(cmd, &request);
        assert_success(&out);
        assert!(stdout(&out).contains(line), "{}", stdout(&out));

        let mut cmd = home.logchef();
        cmd.args(["alerts", command, "-f", "-", "-S", "2", "--output", "json"]);
        let out = run_with_stdin(cmd, &request);
        assert_success(&out);
        let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
        assert_eq!(&printed, data);
    }
}

/// An ungrouped rule gets no samples: `null` from servers up to v2.8.2.
#[test]
fn alerts_test_reads_an_ungrouped_reply_with_null_samples() {
    let reply = json!({
        "value": 3, "threshold_met": false, "execution_time_ms": 5, "rows_returned": 1,
        "warnings": [], "samples": null, "groups_total": 0, "no_data": false
    });
    let server = FakeServer::start(false);
    server.stub("POST", "/api/v1/alerts/test", Stub::data(reply.clone()));
    let home = signed_in("alerts-test-ungrouped", &server);
    let mut request = rule();
    request.as_object_mut().unwrap().remove("group_by");

    let mut cmd = home.logchef();
    cmd.args(["alerts", "test", "-f", "-", "-S", "2"]);
    let out = run_with_stdin(cmd, &request.to_string());
    assert_success(&out);
    assert_eq!(
        stdout(&out),
        "Value:          3\nThreshold met:  no\nNo data:        no\nRows:           1\n\
         Execution:      5 ms\n"
    );
    assert_eq!(stderr(&out), "");

    let mut cmd = home.logchef();
    cmd.args(["alerts", "test", "-f", "-", "-S", "2", "--output", "json"]);
    let out = run_with_stdin(cmd, &request.to_string());
    assert_success(&out);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(printed, reply);
}

fn backtest(home: &TestHome, request: &Value, args: &[&str]) -> std::process::Output {
    let mut cmd = home.logchef();
    cmd.args(["alerts", "backtest", "-f", "-", "-S", "2"])
        .args(args);
    run_with_stdin(cmd, &request.to_string())
}

#[test]
fn alerts_backtest_from_and_to_set_the_end_and_the_range() {
    let server = FakeServer::start(false);
    server.stub(
        "POST",
        "/api/v1/alerts/backtest",
        Stub::data(backtest_result()),
    );
    let home = TestHome::new("alerts-backtest-window");
    let mut config = config_with(&server.url, json!({"token": PAT}));
    config["contexts"]["test"]["defaults"]["timezone"] = json!("Asia/Kolkata");
    home.write_config(&config);

    // RFC3339, and wall-clock in the effective timezone: 21:30 IST is 16:00 UTC.
    let out = backtest(
        &home,
        &rule(),
        &[
            "--from",
            "2026-11-24T10:00:00Z",
            "--to",
            "2026-11-24 21:30:00",
            "--frequency",
            "300",
        ],
    );
    assert_success(&out);
    let out = backtest(
        &home,
        &rule(),
        &["--end", "2026-11-24T16:00:00Z", "--range", "1h"],
    );
    assert_success(&out);
    let sent: Vec<(Value, Value)> = server
        .requests_to("POST", "/api/v1/alerts/backtest")
        .iter()
        .map(|r| {
            let body = r.json();
            (body["end_time"].clone(), body["range_seconds"].clone())
        })
        .collect();
    assert_eq!(
        sent,
        [
            (json!("2026-11-24T16:00:00Z"), json!(6 * 3600)),
            (json!("2026-11-24T16:00:00Z"), json!(3600)),
        ]
    );
}

#[test]
fn alerts_backtest_rejects_a_window_outside_1h_to_7d_or_mixed_with_range() {
    let server = FakeServer::start(false);
    let home = signed_in("alerts-backtest-window-bad", &server);
    for (args, message) in [
        (
            &[
                "--from",
                "2026-11-24T10:00:00Z",
                "--to",
                "2026-11-24T10:30:00Z",
            ][..],
            "spans 30m",
        ),
        (
            &[
                "--from",
                "2026-11-14T10:00:00Z",
                "--to",
                "2026-11-24T10:00:00Z",
            ][..],
            "spans 10d",
        ),
        (
            &[
                "--from",
                "2026-11-24T12:00:00Z",
                "--to",
                "2026-11-24T10:00:00Z",
            ][..],
            "--to must be after --from",
        ),
        (
            &[
                "--from",
                "2026-11-24T10:00:00Z",
                "--to",
                "2026-11-24T16:00:00Z",
                "--range",
                "1h",
            ][..],
            "cannot be used with",
        ),
        (
            &[
                "--from",
                "2026-11-24T10:00:00Z",
                "--to",
                "2026-11-24T16:00:00Z",
                "--end",
                "2026-11-24T16:00:00Z",
            ][..],
            "cannot be used with",
        ),
        (&["--from", "2026-11-24T10:00:00Z"][..], "--to"),
        (&["--end", "yesterday"][..], "Invalid time format"),
    ] {
        let out = backtest(&home, &rule(), args);
        assert!(!out.status.success(), "{args:?}");
        assert!(stderr(&out).contains(message), "{args:?}: {}", stderr(&out));
    }
    assert!(
        server
            .requests_to("POST", "/api/v1/alerts/backtest")
            .is_empty()
    );
}

#[test]
fn alerts_backtest_prints_the_server_warnings_and_whole_result_episodes() {
    let mut result = backtest_result();
    result["coverage"] = json!(0.4167);
    result["step_seconds"] = json!(720);
    result["warnings"] = json!(["the evaluations read 42% of the range"]);
    result["summary"]["episodes"] = json!(5);
    result["summary"]["empty_result_episodes"] = json!(3);
    let server = FakeServer::start(false);
    server.stub("POST", "/api/v1/alerts/backtest", Stub::data(result));
    let home = signed_in("alerts-backtest-warnings", &server);

    let out = backtest(&home, &rule(), &[]);
    assert_success(&out);
    let text = stdout(&out);
    for line in [
        "Evaluated 120 times, every 12m (lookback 5m): coverage 42% of the range",
        "Episodes:         5 (3 whole-result no-data episodes, not in the groups table)",
    ] {
        assert!(text.contains(line), "{line}: {text}");
    }
    assert_eq!(
        stderr(&out),
        "warning: the evaluations read 42% of the range\n"
    );
}

#[test]
fn alerts_backtest_warns_of_partial_coverage_an_older_server_left_unsaid() {
    let server = FakeServer::start(false);
    server.stub(
        "POST",
        "/api/v1/alerts/backtest",
        Stub::data(backtest_result()),
    );
    let home = signed_in("alerts-backtest-coverage", &server);
    let out = backtest(&home, &rule(), &[]);
    assert_success(&out);
    let err = stderr(&out);
    assert!(err.starts_with("warning: "), "{err}");
    for part in ["50%", "shorter than the 5m step", "--from/--to"] {
        assert!(err.contains(part), "{part}: {err}");
    }

    let mut with_warnings_field = backtest_result();
    with_warnings_field["warnings"] = json!([]);
    server.stub(
        "POST",
        "/api/v1/alerts/backtest",
        Stub::data(with_warnings_field),
    );
    let out = backtest(&home, &rule(), &[]);
    assert_success(&out);
    assert!(stdout(&out).contains("coverage 50% of the range"));
    assert_eq!(stderr(&out), "");

    let mut full = backtest_result();
    full["coverage"] = json!(1.0);
    server.stub("POST", "/api/v1/alerts/backtest", Stub::data(full));
    let out = backtest(&home, &rule(), &[]);
    assert_success(&out);
    assert_eq!(stderr(&out), "");
}

#[test]
fn alerts_backtest_shows_the_lowest_value_of_a_below_threshold_rule() {
    let mut result = backtest_result();
    result["groups"] = json!([
        {"group": {"service": "api"}, "episodes": 2, "breaching_evaluations": 18,
         "min_value": 1.5, "max_value": 40},
        {"group": {"service": "web"}, "episodes": 0, "breaching_evaluations": 0,
         "min_value": null, "max_value": null}
    ]);
    let mut older = backtest_result();
    older["groups"] = json!([{"group": {"service": "api"}, "episodes": 2,
                              "breaching_evaluations": 18, "max_value": 40}]);
    let server = FakeServer::start(false);
    let home = signed_in("alerts-backtest-min", &server);
    let mut below = rule();
    below["threshold_operator"] = json!("lt");

    let table = |result: &Value, request: &Value| {
        server.stub(
            "POST",
            "/api/v1/alerts/backtest",
            Stub::data(result.clone()),
        );
        let out = backtest(&home, request, &[]);
        assert_success(&out);
        let text = stdout(&out);
        let mut lines = text.lines().skip_while(|l| !l.starts_with("GROUP"));
        let header = lines
            .next()
            .unwrap()
            .split_whitespace()
            .last()
            .unwrap()
            .to_owned();
        let rows: Vec<String> = lines
            .skip(1)
            .map(|l| l.split_whitespace().last().unwrap().to_owned())
            .collect();
        (header, rows)
    };
    assert_eq!(
        table(&result, &below),
        ("MIN".to_owned(), vec!["1.5".to_owned(), "-".to_owned()])
    );
    assert_eq!(
        table(&result, &rule()),
        ("MAX".to_owned(), vec!["40".to_owned(), "-".to_owned()])
    );
    assert_eq!(
        table(&older, &below),
        ("MAX".to_owned(), vec!["40".to_owned()])
    );
}

fn point(minute: u32, status: &str) -> Value {
    let t = chrono::DateTime::parse_from_rfc3339("2026-11-24T10:00:00Z").unwrap()
        + chrono::Duration::minutes(minute.into());
    json!({"t": t.to_rfc3339_opts(chrono::SecondsFormat::Secs, true), "status": status,
           "value": null, "firing_groups": u32::from(status == "firing")})
}

#[test]
fn alerts_backtest_lists_the_episodes_and_the_range_in_the_effective_timezone() {
    let mut result = backtest_result();
    result["series"] = json!([
        point(0, "ok"),
        point(5, "firing"),
        point(10, "error"),
        point(15, "ok"),
        point(20, "error"),
        point(25, "no_data"),
        point(30, "firing"),
        point(35, "ok"),
        point(40, "ok"),
        point(45, "firing"),
    ]);
    let server = FakeServer::start(false);
    server.stub("POST", "/api/v1/alerts/backtest", Stub::data(result));
    let home = signed_in_at("alerts-backtest-episodes", &server, "Asia/Kolkata");

    let out = backtest(&home, &rule(), &[]);
    assert_success(&out);
    let text = stdout(&out);
    assert!(
        text.contains(
            "Range:            2026-11-24 15:30:00 to 2026-11-25 15:30:00 Asia/Kolkata\n"
        ),
        "{text}"
    );
    assert!(
        text.contains(
            "\nFiring or no-data episodes (Asia/Kolkata):\n\
             2026-11-24 15:35:00 to 2026-11-24 15:45:00\n\
             2026-11-24 15:55:00 to 2026-11-24 16:05:00\n\
             2026-11-24 16:15:00 to ongoing at the end of the range\n\n"
        ),
        "{text}"
    );
}

#[test]
fn alerts_backtest_lists_at_most_20_episodes() {
    let mut result = backtest_result();
    result["series"] = (0..50)
        .map(|i| point(i * 5, if i % 2 == 0 { "firing" } else { "ok" }))
        .collect();
    let server = FakeServer::start(false);
    server.stub("POST", "/api/v1/alerts/backtest", Stub::data(result));
    let home = signed_in("alerts-backtest-episodes-cap", &server);

    let out = backtest(&home, &rule(), &[]);
    assert_success(&out);
    let text = stdout(&out);
    let listed: Vec<&str> = text
        .lines()
        .skip_while(|l| !l.starts_with("Firing or no-data episodes"))
        .skip(1)
        .take_while(|l| !l.is_empty())
        .collect();
    assert_eq!(listed.len(), 21, "{text}");
    assert_eq!(listed[0], "2026-11-24 10:00:00 to 2026-11-24 10:05:00");
    assert_eq!(listed[19], "2026-11-24 13:10:00 to 2026-11-24 13:15:00");
    assert_eq!(listed[20], "... and 5 more");
}

fn create_rule_body() -> Value {
    json!({
        "name": "5xx burst",
        "query_language": "logchefql",
        "editor_mode": "condition",
        "query": "status>=500 | count() as value by service",
        "lookback_seconds": 300,
        "frequency_seconds": 60,
        "threshold_operator": "gt",
        "threshold_value": 10,
        "severity": "critical"
    })
}

fn paused_alert() -> Value {
    let mut a = alert();
    a["id"] = json!(12);
    a["is_active"] = json!(false);
    a["last_state"] = json!("resolved");
    a
}

#[test]
fn alerts_get_prints_detail_and_raw_json() {
    let server = FakeServer::start(false);
    server.stub("GET", "/api/v1/alerts/4", Stub::data(alert()));
    let home = signed_in("alerts-get", &server);

    let out = logchef(&home, &["alerts", "get", "4"]);
    assert_success(&out);
    let text = stdout(&out);
    for line in [
        "ID:               4",
        "Name:             5xx burst",
        "Source:           2",
        "Severity:         critical",
        "Active:           yes",
        "Threshold:        > 10 over 5m every 1m",
    ] {
        assert!(text.contains(line), "{line}: {text}");
    }

    let out = logchef(&home, &["alerts", "get", "4", "--output", "json"]);
    assert_success(&out);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(printed, alert());
}

#[test]
fn alerts_create_fills_source_omits_is_active_and_reports_resume_command() {
    let server = FakeServer::start(false);
    server.stub("GET", "/api/v1/alerts", Stub::data(json!([])));
    server.stub("POST", "/api/v1/alerts", Stub::data(paused_alert()));
    let home = signed_in("alerts-create", &server);
    let file = home.root.join("rule.json");
    std::fs::write(&file, create_rule_body().to_string()).unwrap();

    let out = logchef(
        &home,
        &["alerts", "create", "-f", file.to_str().unwrap(), "-S", "2"],
    );
    assert_success(&out);

    let mut expected_sent = create_rule_body();
    expected_sent["source_id"] = json!(2);
    let posts = server.requests_to("POST", "/api/v1/alerts");
    assert_eq!(posts.len(), 1);
    assert_eq!(posts[0].json(), expected_sent);
    assert!(posts[0].json().get("is_active").is_none());

    let text = stdout(&out);
    assert!(
        text.contains("Created alert rule 12 \"5xx burst\" on source 2. Active: no."),
        "{text}"
    );
    assert!(text.contains("logchef alerts resume 12"), "{text}");

    let out = logchef(
        &home,
        &[
            "alerts",
            "create",
            "-f",
            file.to_str().unwrap(),
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(printed["action"], "created");
    assert_eq!(printed["id"], 12);
    assert_eq!(printed["saved"], true);
    assert_eq!(printed["alert"], paused_alert());
    assert!(server.requests_to("GET", "/api/v1/meta").is_empty());
}

#[test]
fn alerts_create_refuses_unknown_keys_before_calling_server() {
    let server = FakeServer::start(false);
    let home = signed_in("alerts-create-unknown-key", &server);
    let mut bad = create_rule_body();
    bad["treshold_value"] = json!(20);
    let mut cmd = home.logchef();
    cmd.args(["alerts", "create", "-f", "-", "-S", "2"]);
    let out = run_with_stdin(cmd, &bad.to_string());
    assert!(!out.status.success());
    assert!(stderr(&out).contains("treshold_value"), "{}", stderr(&out));
    assert!(server.requests_to("POST", "/api/v1/alerts").is_empty());
    assert!(server.requests_to("GET", "/api/v1/alerts").is_empty());
}

#[test]
fn alerts_create_duplicate_modes_default_if_not_exists_and_allow_duplicate() {
    let server = FakeServer::start(false);
    server.stub("GET", "/api/v1/alerts", Stub::data(json!([alert()])));
    server.stub("POST", "/api/v1/alerts", Stub::data(paused_alert()));
    let home = signed_in("alerts-create-dup", &server);
    let file = home.root.join("rule.json");
    std::fs::write(&file, create_rule_body().to_string()).unwrap();
    let f = file.to_str().unwrap();

    // Default: fails without posting
    let out = logchef(&home, &["alerts", "create", "-f", f, "-S", "2"]);
    assert!(!out.status.success());
    let err = stderr(&out);
    assert!(
        err.contains("A rule named \"5xx burst\" already exists on source 2 (id 4)"),
        "{err}"
    );
    assert!(err.contains("--if-not-exists"), "{err}");
    assert!(err.contains("--allow-duplicate"), "{err}");
    assert!(server.requests_to("POST", "/api/v1/alerts").is_empty());

    // --if-not-exists: exits 0, sends no POST
    let out = logchef(
        &home,
        &[
            "alerts",
            "create",
            "-f",
            f,
            "-S",
            "2",
            "--if-not-exists",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(printed["action"], "exists");
    assert_eq!(printed["id"], 4);
    assert_eq!(printed["saved"], false);
    assert_eq!(printed["alert"], alert());
    assert!(server.requests_to("POST", "/api/v1/alerts").is_empty());

    // --allow-duplicate: posts a second rule
    let out = logchef(
        &home,
        &["alerts", "create", "-f", f, "-S", "2", "--allow-duplicate"],
    );
    assert_success(&out);
    assert_eq!(server.requests_to("POST", "/api/v1/alerts").len(), 1);
}

fn dry_run_create_alert() -> Value {
    json!({
        "id": 0,
        "source_id": 2,
        "name": "5xx burst",
        "query_language": "logchefql",
        "editor_mode": "condition",
        "query": "status>=500 | count() as value by service",
        "condition_json": "status>=500",
        "lookback_seconds": 300,
        "threshold_operator": "gt",
        "threshold_value": 10,
        "frequency_seconds": 60,
        "severity": "critical",
        "destination_ids": [3],
        "group_by": ["service"],
        "no_data_policy": "zero",
        "notify_on_resolve": true,
        "is_active": false,
        "last_state": "resolved"
    })
}

#[test]
fn alerts_dry_run_requires_server_capability_and_never_sends_dry_run() {
    let server = FakeServer::start(false);
    // Older server: /api/v1/meta has no capabilities object.
    server.stub(
        "GET",
        "/api/v1/meta",
        Stub::data(json!({"version": "2.8.0"})),
    );
    let home = signed_in("alerts-dry-run-old-server", &server);

    let mut cmd = home.logchef();
    cmd.args(["alerts", "create", "-f", "-", "-S", "2", "--dry-run"]);
    let out = run_with_stdin(cmd, &create_rule_body().to_string());
    assert!(!out.status.success());
    let err = stderr(&out);
    assert!(err.contains("too old for --dry-run"), "{err}");
    assert!(server.requests_to("POST", "/api/v1/alerts").is_empty());
    assert!(
        server
            .requests_to("POST", "/api/v1/alerts/preview")
            .is_empty()
    );
    assert!(server.requests_to("POST", "/api/v1/alerts/test").is_empty());

    // Server explicitly advertising alert_dry_run: false.
    server.stub(
        "GET",
        "/api/v1/meta",
        Stub::data(json!({"version": "2.8.0", "capabilities": {"alert_dry_run": false}})),
    );
    let mut cmd = home.logchef();
    cmd.args(["alerts", "update", "4", "-f", "-", "--dry-run"]);
    let out = run_with_stdin(cmd, r#"{"threshold_value": 25}"#);
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("too old for --dry-run"),
        "{}",
        stderr(&out)
    );
    assert!(server.requests_to("GET", "/api/v1/alerts/4").is_empty());
    assert!(server.requests_to("PUT", "/api/v1/alerts/4").is_empty());
    assert!(
        server
            .requests_to("PUT", "/api/v1/alerts/4/preview")
            .is_empty()
    );
    assert!(server.requests_to("POST", "/api/v1/alerts/test").is_empty());

    // Mixed-version rolling upgrade: /meta hits a new replica, but /preview hits an old replica (405 / 404).
    server.stub(
        "GET",
        "/api/v1/meta",
        Stub::data(json!({"version": "2.9.0", "capabilities": {"alert_dry_run": true}})),
    );
    server.stub("GET", "/api/v1/alerts", Stub::data(json!([])));
    server.stub(
        "POST",
        "/api/v1/alerts/preview",
        Stub::json(405, json!("Method Not Allowed")),
    );
    let mut cmd = home.logchef();
    cmd.args(["alerts", "create", "-f", "-", "-S", "2", "--dry-run"]);
    let out = run_with_stdin(cmd, &create_rule_body().to_string());
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("too old for --dry-run"),
        "{}",
        stderr(&out)
    );
    assert!(server.requests_to("POST", "/api/v1/alerts").is_empty());

    server.stub(
        "GET",
        "/api/v1/alerts/4",
        Stub::data(stored_alert_for_preview()),
    );
    server.stub(
        "PUT",
        "/api/v1/alerts/4/preview",
        Stub::json(
            404,
            json!({"status": "error", "message": "API route not found", "error_type": "NotFoundError"}),
        ),
    );
    let mut cmd = home.logchef();
    cmd.args(["alerts", "update", "4", "-f", "-", "--dry-run"]);
    let out = run_with_stdin(cmd, r#"{"threshold_value": 25}"#);
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("too old for --dry-run"),
        "{}",
        stderr(&out)
    );
    assert!(server.requests_to("PUT", "/api/v1/alerts/4").is_empty());

    // A 404 with the server's JSON NotFoundError body stays "Alert not found".
    server.stub(
        "PUT",
        "/api/v1/alerts/4/preview",
        Stub::json(
            404,
            json!({"status": "error", "message": "Alert not found", "error_type": "NotFoundError"}),
        ),
    );
    let mut cmd = home.logchef();
    cmd.args([
        "alerts",
        "update",
        "4",
        "-f",
        "-",
        "--dry-run",
        "--output",
        "json",
    ]);
    let out = run_with_stdin(cmd, r#"{"threshold_value": 25}"#);
    assert!(!out.status.success());
    let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
    assert_eq!(err_json["error"]["status"], 404);
    assert_eq!(err_json["error"]["error_type"], "NotFoundError");
    assert_eq!(err_json["error"]["message"], "Alert not found");
}

#[test]
fn alerts_create_dry_run_uses_server_preview_and_test() {
    let server = FakeServer::start(false);
    let preview_alert = dry_run_create_alert();
    server.stub("GET", "/api/v1/alerts", Stub::data(json!([])));
    server.stub(
        "POST",
        "/api/v1/alerts/preview",
        Stub::data(json!({
            "dry_run": true,
            "alert": preview_alert,
            "group_by_changed": false
        })),
    );
    server.stub("POST", "/api/v1/alerts/test", Stub::data(test_result()));
    let home = signed_in("alerts-create-dry-run", &server);
    let mut body = create_rule_body();
    body["destination_ids"] = json!([3]);

    let mut cmd = home.logchef();
    cmd.args(["alerts", "create", "-f", "-", "-S", "2", "--dry-run"]);
    let out = run_with_stdin(cmd, &body.to_string());
    assert_success(&out);
    assert!(server.requests_to("POST", "/api/v1/alerts").is_empty());
    let previews = server.requests_to("POST", "/api/v1/alerts/preview");
    assert_eq!(previews.len(), 1);
    assert_eq!(previews[0].path, "/api/v1/alerts/preview");
    assert_eq!(server.requests_to("POST", "/api/v1/alerts/test").len(), 1);
    assert_eq!(
        server.requests_to("POST", "/api/v1/alerts/test")[0].json(),
        json!({
            "source_id": 2,
            "query_language": "logchefql",
            "editor_mode": "condition",
            "query": "status>=500 | count() as value by service",
            "condition_json": "status>=500",
            "lookback_seconds": 300,
            "threshold_operator": "gt",
            "threshold_value": 10,
            "group_by": ["service"],
            "no_data_policy": "zero"
        })
    );
    let text = stdout(&out);
    assert!(text.contains("ID:               (unsaved)"), "{text}");
    assert!(text.contains("Name:             5xx burst"), "{text}");
    assert!(text.contains("Dry run: nothing was saved."), "{text}");
    assert!(!text.contains("Write access was not checked"), "{text}");
    assert_eq!(stderr(&out), "Warning: 2 groups have no data\n");

    let mut cmd = home.logchef();
    cmd.args([
        "alerts",
        "create",
        "-f",
        "-",
        "-S",
        "2",
        "--dry-run",
        "--output",
        "json",
    ]);
    let out = run_with_stdin(cmd, &body.to_string());
    assert_success(&out);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(
        printed,
        json!({
            "action": "dry_run",
            "id": null,
            "saved": false,
            "alert": preview_alert,
            "test": test_result()
        })
    );
    assert_eq!(stderr(&out), "Warning: 2 groups have no data\n");
}

#[test]
fn alerts_create_dry_run_with_named_source_writes_no_cache_dir_or_files() {
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/teams/1/sources",
        Stub::data(json!([{"id": 2, "name": "app-logs"}])),
    );
    server.stub("GET", "/api/v1/alerts", Stub::data(json!([])));
    server.stub(
        "POST",
        "/api/v1/alerts/preview",
        Stub::data(json!({
            "dry_run": true,
            "alert": dry_run_create_alert(),
            "group_by_changed": false
        })),
    );
    server.stub("POST", "/api/v1/alerts/test", Stub::data(test_result()));
    let home = signed_in("alerts-create-dry-run-nocache", &server);

    let mut cmd = home.logchef();
    cmd.args([
        "alerts",
        "create",
        "-f",
        "-",
        "-t",
        "1",
        "-S",
        "app-logs",
        "--dry-run",
    ]);
    let out = run_with_stdin(cmd, &create_rule_body().to_string());
    assert_success(&out);
    assert!(
        !home.root.join(".cache").exists(),
        "dry-run created .cache directory under test HOME"
    );
    assert!(server.requests_to("POST", "/api/v1/alerts").is_empty());
    let previews = server.requests_to("POST", "/api/v1/alerts/preview");
    assert_eq!(previews.len(), 1);
    assert_eq!(previews[0].path, "/api/v1/alerts/preview");
}

#[test]
fn alerts_dry_run_surfaces_403_for_oauth_and_creator_denied() {
    let server = FakeServer::start(true);
    server.stub("GET", "/api/v1/alerts", Stub::data(json!([])));
    server.stub(
        "POST",
        "/api/v1/alerts/preview",
        Stub::json(
            403,
            json!({
                "status": "error",
                "message": "API token does not have the required scope alerts:write",
                "error_type": "AuthorizationError"
            }),
        )
        .header(
            "WWW-Authenticate",
            r#"Bearer error="insufficient_scope", scope="alerts:write""#,
        ),
    );

    let oauth_home = TestHome::new("alerts-create-dry-run-oauth-403");
    let grant = server.issue_grant(false);
    oauth_home.write_config(&config_with(&server.url, json!({"oauth": grant})));
    let mut cmd = oauth_home.logchef();
    cmd.args(["alerts", "create", "-f", "-", "-S", "2", "--dry-run"]);
    let out = run_with_stdin(cmd, &create_rule_body().to_string());
    assert!(!out.status.success());
    let err = stderr(&out);
    assert!(
        err.contains("A `logchef auth` sign-in cannot hold the alerts:write scope"),
        "{err}"
    );
    assert!(err.contains("API token"), "{err}");
    assert!(server.requests_to("POST", "/api/v1/alerts").is_empty());
    assert!(server.requests_to("POST", "/api/v1/alerts/test").is_empty());

    // Non-owner creator-denied 403 on update --dry-run emits structured JSON error on stderr.
    server.stub(
        "GET",
        "/api/v1/alerts/4",
        Stub::data(stored_alert_for_preview()),
    );
    server.stub(
        "PUT",
        "/api/v1/alerts/4/preview",
        Stub::json(
            403,
            json!({
                "status": "error",
                "message": "Only the creator or a global admin can edit this alert",
                "error_type": "AuthorizationError"
            }),
        ),
    );
    let pat_home = signed_in("alerts-update-dry-run-creator-403", &server);
    let mut cmd = pat_home.logchef();
    cmd.args([
        "alerts",
        "update",
        "4",
        "-f",
        "-",
        "--dry-run",
        "--output",
        "json",
    ]);
    let out = run_with_stdin(cmd, r#"{"name": "hijack"}"#);
    assert!(!out.status.success());
    assert_eq!(stdout(&out), "");
    let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
    assert_eq!(err_json["error"]["status"], 403);
    assert_eq!(err_json["error"]["error_type"], "AuthorizationError");
    assert!(
        err_json["error"]["message"]
            .as_str()
            .unwrap()
            .contains("Only the creator of alert rule 4"),
        "{err_json}"
    );
    assert!(server.requests_to("POST", "/api/v1/alerts/test").is_empty());
}

#[test]
fn alerts_update_sends_only_patch_keys_and_accepts_get_output() {
    let server = FakeServer::start(false);
    let mut updated = alert();
    updated["threshold_value"] = json!(25);
    server.stub("GET", "/api/v1/alerts/4", Stub::data(alert()));
    server.stub("PUT", "/api/v1/alerts/4", Stub::data(updated.clone()));
    let home = signed_in("alerts-update", &server);

    let mut cmd = home.logchef();
    cmd.args(["alerts", "update", "4", "-f", "-"]);
    let out = run_with_stdin(cmd, r#"{"threshold_value": 25}"#);
    assert_success(&out);
    assert!(server.requests_to("GET", "/api/v1/alerts/4").is_empty());
    let puts = server.requests_to("PUT", "/api/v1/alerts/4");
    assert_eq!(puts.len(), 1);
    assert_eq!(puts[0].json(), json!({"threshold_value": 25}));

    let mut from_get = alert();
    from_get["threshold_value"] = json!(25);
    let mut cmd = home.logchef();
    cmd.args(["alerts", "update", "4", "-f", "-", "--output", "json"]);
    let out = run_with_stdin(cmd, &from_get.to_string());
    assert_success(&out);
    let puts = server.requests_to("PUT", "/api/v1/alerts/4");
    assert_eq!(puts.len(), 2);
    let sent = puts[1].json();
    for readonly in [
        "id",
        "source_id",
        "created_at",
        "updated_at",
        "last_state",
        "instance_counts",
    ] {
        assert!(sent.get(readonly).is_none(), "{readonly} was sent: {sent}");
    }
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(printed["action"], "updated");
    assert_eq!(printed["saved"], true);

    let mut moved = alert();
    moved["source_id"] = json!(99);
    let mut cmd = home.logchef();
    cmd.args(["alerts", "update", "4", "-f", "-"]);
    let out = run_with_stdin(cmd, &moved.to_string());
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("cannot move between sources"),
        "{}",
        stderr(&out)
    );
    assert_eq!(server.requests_to("PUT", "/api/v1/alerts/4").len(), 2);
    assert!(server.requests_to("GET", "/api/v1/meta").is_empty());
}

fn stored_alert_for_preview() -> Value {
    json!({
        "id": 4,
        "source_id": 2,
        "name": "5xx burst",
        "query_language": "logchefql",
        "editor_mode": "condition",
        "query": "status>=500 | count() as value by service",
        "condition_json": "status>=500",
        "lookback_seconds": 300,
        "threshold_operator": "gt",
        "threshold_value": 50,
        "frequency_seconds": 60,
        "severity": "critical",
        "destination_ids": [],
        "group_by": ["service"],
        "no_data_policy": "zero",
        "notify_on_resolve": true,
        "is_active": true,
        "last_state": "resolved",
        "created_at": "2026-11-01T00:00:00Z",
        "updated_at": "2026-11-01T00:00:00Z"
    })
}

#[test]
fn alerts_update_dry_run_uses_server_preview_renders_changes_and_warns_on_regroup() {
    let stored = stored_alert_for_preview();
    let mut updated = stored.clone();
    updated["threshold_value"] = json!(25);

    let server = FakeServer::start(false);
    server.stub("GET", "/api/v1/alerts/4", Stub::data(stored.clone()));
    server.stub(
        "PUT",
        "/api/v1/alerts/4/preview",
        Stub::data(json!({
            "dry_run": true,
            "alert": updated,
            "group_by_changed": false
        })),
    );
    server.stub("POST", "/api/v1/alerts/test", Stub::data(test_result()));
    let home = signed_in("alerts-update-dry-run", &server);

    // Empty patch fails locally before calling /meta or GET.
    let mut cmd = home.logchef();
    cmd.args([
        "alerts",
        "update",
        "4",
        "-f",
        "-",
        "--dry-run",
        "--output",
        "json",
    ]);
    let out = run_with_stdin(cmd, "{}");
    assert!(!out.status.success());
    let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
    assert_eq!(err_json["error"]["status"], Value::Null);
    assert_eq!(err_json["error"]["error_type"], "invalid_input");
    assert!(
        err_json["error"]["message"]
            .as_str()
            .unwrap()
            .contains("no updatable fields"),
        "{err_json}"
    );
    assert!(server.requests_to("GET", "/api/v1/meta").is_empty());
    assert!(server.requests_to("GET", "/api/v1/alerts/4").is_empty());

    // Normal patch dry run sends PUT /preview, diffs GET vs returned alert, and tests it.
    let mut cmd = home.logchef();
    cmd.args([
        "alerts",
        "update",
        "4",
        "-f",
        "-",
        "--dry-run",
        "--output",
        "json",
    ]);
    let out = run_with_stdin(cmd, r#"{"threshold_value": 25}"#);
    assert_success(&out);
    assert!(server.requests_to("PUT", "/api/v1/alerts/4").is_empty());
    let previews = server.requests_to("PUT", "/api/v1/alerts/4/preview");
    assert_eq!(previews.len(), 1);
    assert_eq!(previews[0].path, "/api/v1/alerts/4/preview");
    assert_eq!(previews[0].json(), json!({"threshold_value": 25}));
    assert_eq!(
        server.requests_to("POST", "/api/v1/alerts/test")[0].json(),
        json!({
            "source_id": 2,
            "query_language": "logchefql",
            "editor_mode": "condition",
            "query": "status>=500 | count() as value by service",
            "condition_json": "status>=500",
            "lookback_seconds": 300,
            "threshold_operator": "gt",
            "threshold_value": 25,
            "group_by": ["service"],
            "no_data_policy": "zero"
        })
    );
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(
        printed,
        json!({
            "action": "dry_run",
            "id": 4,
            "saved": false,
            "alert": updated,
            "changes": {"threshold_value": {"from": 50, "to": 25}},
            "test": test_result()
        })
    );
    assert_eq!(stderr(&out), "Warning: 2 groups have no data\n");

    // Server-derived group_by change sets group_by_changed: true -> stderr warning + diff.
    let mut regrouped = stored.clone();
    regrouped["query"] = json!("status>=500 | count() as value by host");
    regrouped["group_by"] = json!(["host"]);
    server.stub(
        "PUT",
        "/api/v1/alerts/4/preview",
        Stub::data(json!({
            "dry_run": true,
            "alert": regrouped,
            "group_by_changed": true
        })),
    );
    let mut cmd = home.logchef();
    cmd.args([
        "alerts",
        "update",
        "4",
        "-f",
        "-",
        "--dry-run",
        "--output",
        "json",
    ]);
    let out = run_with_stdin(
        cmd,
        r#"{"query": "status>=500 | count() as value by host"}"#,
    );
    assert_success(&out);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(
        printed["changes"]["group_by"],
        json!({"from": ["service"], "to": ["host"]})
    );
    assert_eq!(printed["alert"], regrouped);
    assert_eq!(
        server.requests_to("POST", "/api/v1/alerts/test")[1].json()["group_by"],
        json!(["host"])
    );
    assert!(
        stderr(&out).contains("closes open firing episodes"),
        "{}",
        stderr(&out)
    );

    // Server 400 validation error surfaces cleanly through JSON error contract without calling /alerts/test.
    server.stub(
        "PUT",
        "/api/v1/alerts/4/preview",
        Stub::json(
            400,
            json!({
                "status": "error",
                "message": "invalid alert configuration: lookback_seconds must be greater than zero",
                "error_type": "ValidationError"
            }),
        ),
    );
    let mut cmd = home.logchef();
    cmd.args([
        "alerts",
        "update",
        "4",
        "-f",
        "-",
        "--dry-run",
        "--output",
        "json",
    ]);
    let out = run_with_stdin(cmd, r#"{"lookback_seconds": 0}"#);
    assert!(!out.status.success());
    assert_eq!(stdout(&out), "");
    let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
    assert_eq!(err_json["error"]["status"], 400);
    assert_eq!(err_json["error"]["error_type"], "ValidationError");
    assert!(
        err_json["error"]["message"]
            .as_str()
            .unwrap()
            .contains("lookback_seconds"),
        "{err_json}"
    );
    assert_eq!(server.requests_to("POST", "/api/v1/alerts/test").len(), 2);

    // Malformed field types fail locally before any server call.
    for bad_patch in [r#"{"is_active": "false"}"#, r#"{"labels": {"env": 123}}"#] {
        let mut cmd = home.logchef();
        cmd.args([
            "alerts",
            "update",
            "4",
            "-f",
            "-",
            "--dry-run",
            "--output",
            "json",
        ]);
        let out = run_with_stdin(cmd, bad_patch);
        assert!(!out.status.success(), "{bad_patch}");
        assert_eq!(stdout(&out), "");
        let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
        assert_eq!(err_json["error"]["status"], Value::Null);
        assert_eq!(err_json["error"]["error_type"], "invalid_input");
    }
    assert_eq!(server.requests_to("POST", "/api/v1/alerts/test").len(), 2);
}

#[test]
fn alerts_update_dry_run_renaming_legacy_rule_succeeds_with_warning() {
    let mut legacy = stored_alert_for_preview();
    legacy["frequency_seconds"] = json!(5);
    legacy["destination_ids"] = json!([99]);
    let mut renamed = legacy.clone();
    renamed["name"] = json!("Renamed rule");

    let server = FakeServer::start(false);
    server.stub("GET", "/api/v1/alerts/4", Stub::data(legacy));
    server.stub(
        "PUT",
        "/api/v1/alerts/4/preview",
        Stub::data(json!({
            "dry_run": true,
            "alert": renamed,
            "group_by_changed": false
        })),
    );
    server.stub(
        "POST",
        "/api/v1/alerts/test",
        Stub::json(
            400,
            json!({"status": "error", "message": "legacy query syntax rejected", "error_type": "ValidationError"}),
        ),
    );
    let home = signed_in("alerts-update-dry-run-legacy", &server);

    let mut cmd = home.logchef();
    cmd.args([
        "alerts",
        "update",
        "4",
        "-f",
        "-",
        "--dry-run",
        "--output",
        "json",
    ]);
    let out = run_with_stdin(cmd, r#"{"name": "Renamed rule"}"#);
    assert_success(&out);
    assert!(server.requests_to("PUT", "/api/v1/alerts/4").is_empty());
    assert_eq!(
        server.requests_to("PUT", "/api/v1/alerts/4/preview")[0].path,
        "/api/v1/alerts/4/preview"
    );
    assert!(
        stderr(&out).contains("Warning: skipped test evaluation: legacy query syntax rejected"),
        "{}",
        stderr(&out)
    );
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(
        printed,
        json!({
            "action": "dry_run",
            "id": 4,
            "saved": false,
            "alert": renamed,
            "changes": {"name": {"from": "5xx burst", "to": "Renamed rule"}},
            "test": null
        })
    );
}

#[test]
fn alerts_create_rejects_malformed_json_and_field_types_with_json_error() {
    let server = FakeServer::start(false);
    let home = signed_in("alerts-create-bad-types", &server);

    let mut cmd = home.logchef();
    cmd.args(["alerts", "create", "-f", "-", "-S", "2", "--output", "json"]);
    let out = run_with_stdin(cmd, "{not json");
    assert!(!out.status.success());
    assert_eq!(stdout(&out), "");
    let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
    assert_eq!(err_json["error"]["status"], Value::Null);
    assert_eq!(err_json["error"]["error_type"], "invalid_input");

    for bad in [
        json!({"name": "5xx", "is_active": "false"}),
        json!({"name": "5xx", "labels": {"env": 123}}),
    ] {
        let mut cmd = home.logchef();
        cmd.args([
            "alerts",
            "create",
            "-f",
            "-",
            "-S",
            "2",
            "--dry-run",
            "--output",
            "json",
        ]);
        let out = run_with_stdin(cmd, &bad.to_string());
        assert!(!out.status.success());
        assert_eq!(stdout(&out), "");
        let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
        assert_eq!(err_json["error"]["status"], Value::Null);
        assert_eq!(err_json["error"]["error_type"], "invalid_input");
    }
    assert!(server.requests_to("POST", "/api/v1/alerts").is_empty());
    assert!(server.requests_to("POST", "/api/v1/alerts/test").is_empty());
}

#[test]
fn alerts_pause_and_resume_send_only_is_active_and_help_warns_about_firing_groups() {
    let server = FakeServer::start(false);
    let mut paused = alert();
    paused["is_active"] = json!(false);
    server.stub("PUT", "/api/v1/alerts/4", Stub::data(paused));
    let home = signed_in("alerts-pause-resume", &server);

    let help = logchef(&home, &["alerts", "pause", "--help"]);
    assert_success(&help);
    let help_text = stdout(&help);
    assert!(help_text.contains("firing"), "{help_text}");
    assert!(help_text.contains("alerts resolve"), "{help_text}");

    let out = logchef(&home, &["alerts", "pause", "4", "--output", "json"]);
    assert_success(&out);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(printed["action"], "paused");
    assert_eq!(printed["saved"], true);

    server.stub("PUT", "/api/v1/alerts/4", Stub::data(alert()));
    let out = logchef(&home, &["alerts", "resume", "4"]);
    assert_success(&out);
    assert!(
        stdout(&out).contains("Resumed alert rule 4 \"5xx burst\" on source 2."),
        "{}",
        stdout(&out)
    );

    let puts = server.requests_to("PUT", "/api/v1/alerts/4");
    assert_eq!(puts.len(), 2);
    assert_eq!(puts[0].json(), json!({"is_active": false}));
    assert_eq!(puts[1].json(), json!({"is_active": true}));
}

#[test]
fn alerts_delete_requires_yes_without_terminal_and_deletes_with_yes() {
    let server = FakeServer::start(false);
    server.stub("GET", "/api/v1/alerts/4", Stub::data(alert()));
    server.stub(
        "DELETE",
        "/api/v1/alerts/4",
        Stub::data(json!({"message": "Alert deleted"})),
    );
    let home = signed_in("alerts-delete", &server);

    let out = logchef(&home, &["alerts", "delete", "4"]);
    assert!(!out.status.success());
    assert!(
        stderr(&out)
            .contains("Refusing to delete alert rule 4 without --yes: stdin is not a terminal."),
        "{}",
        stderr(&out)
    );
    assert!(server.requests_to("DELETE", "/api/v1/alerts/4").is_empty());

    let out = logchef(&home, &["alerts", "delete", "4", "--output", "json"]);
    assert!(!out.status.success());
    assert_eq!(stdout(&out), "");
    let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
    assert_eq!(err_json["error"]["status"], Value::Null);
    assert_eq!(err_json["error"]["error_type"], "invalid_input");
    assert!(
        err_json["error"]["message"]
            .as_str()
            .unwrap()
            .contains("Refusing to delete alert rule 4 without --yes"),
        "{err_json}"
    );

    let out = logchef(
        &home,
        &["alerts", "delete", "4", "--yes", "--output", "json"],
    );
    assert_success(&out);
    assert_eq!(server.requests_to("DELETE", "/api/v1/alerts/4").len(), 1);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(
        printed,
        json!({"action": "deleted", "id": 4, "saved": true, "alert": null})
    );
}

#[test]
fn alerts_resolve_sends_optional_group_key_and_handles_nothing_firing() {
    let server = FakeServer::start(false);
    server.stub(
        "POST",
        "/api/v1/alerts/4/resolve",
        Stub::data(json!({"message": "Alert resolved"})),
    );
    let home = signed_in("alerts-resolve", &server);

    let help = logchef(&home, &["alerts", "resolve", "--help"]);
    assert_success(&help);
    let help_text = stdout(&help);
    assert!(help_text.contains(r#"["api"]"#), "{help_text}");
    assert!(help_text.contains("alerts instances"), "{help_text}");

    let out = logchef(&home, &["alerts", "resolve", "4"]);
    assert_success(&out);
    assert!(stdout(&out).contains("Resolved alert rule 4."));

    let out = logchef(
        &home,
        &[
            "alerts",
            "resolve",
            "4",
            "--group-key",
            r#"["api"]"#,
            "--message",
            "deploy rolled back",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(
        printed,
        json!({"action": "resolved", "id": 4, "saved": true, "alert": null})
    );

    let posts = server.requests_to("POST", "/api/v1/alerts/4/resolve");
    assert_eq!(posts.len(), 2);
    assert_eq!(posts[0].json(), json!({}));
    assert_eq!(
        posts[1].json(),
        json!({"group_key": r#"["api"]"#, "message": "deploy rolled back"})
    );

    server.stub(
        "POST",
        "/api/v1/alerts/4/resolve",
        Stub::json(
            404,
            json!({"status": "error", "message": "Alert is not active", "error_type": "NotFoundError"}),
        ),
    );
    let out = logchef(&home, &["alerts", "resolve", "4"]);
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("Rule 4 has nothing firing to resolve."),
        "{}",
        stderr(&out)
    );

    let out = logchef(&home, &["alerts", "resolve", "4", "--output", "json"]);
    assert!(!out.status.success());
    assert_eq!(stdout(&out), "");
    let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
    assert_eq!(
        err_json,
        json!({
            "error": {
                "message": "Rule 4 has nothing firing to resolve.",
                "status": 404,
                "error_type": "NotFoundError"
            }
        })
    );
}

#[test]
fn alerts_history_and_instances_render_tables_and_raw_json() {
    let history = json!([{
        "id": 11, "alert_id": 4, "group_key": r#"["api"]"#, "group": {"service": "api"},
        "status": "triggered", "triggered_at": "2026-11-25T10:00:00Z", "value": 14.0,
        "message": "threshold exceeded",
        "deliveries": [{"destination_id": 3, "destination_name": "oncall", "status": "sent"}]
    }]);
    let instances = json!([{
        "alert_id": 4, "group_key": r#"["api"]"#, "group": {"service": "api"},
        "state": "firing", "value": 14.0,
        "state_since": "2026-11-25T10:00:00Z", "last_seen_at": "2026-11-25T10:05:00Z"
    }]);
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/alerts/4/history",
        Stub::data(history.clone()),
    );
    server.stub(
        "GET",
        "/api/v1/alerts/4/instances",
        Stub::data(instances.clone()),
    );
    let home = signed_in("alerts-history-instances", &server);

    let out = logchef(&home, &["alerts", "history", "4", "--limit", "5"]);
    assert_success(&out);
    assert_eq!(
        server.requests_to("GET", "/api/v1/alerts/4/history")[0].path,
        "/api/v1/alerts/4/history?limit=5"
    );
    assert!(stdout(&out).contains("triggered"), "{}", stdout(&out));
    assert!(stdout(&out).contains("1/1 sent"), "{}", stdout(&out));

    let out = logchef(&home, &["alerts", "history", "4", "--output", "json"]);
    assert_success(&out);
    assert_eq!(
        serde_json::from_str::<Value>(&stdout(&out)).unwrap(),
        history
    );

    let out = logchef(&home, &["alerts", "instances", "4"]);
    assert_success(&out);
    assert!(stdout(&out).contains("firing"), "{}", stdout(&out));
    assert!(stdout(&out).contains("service=api"), "{}", stdout(&out));
    assert!(stdout(&out).contains(r#"["api"]"#), "{}", stdout(&out));

    let out = logchef(&home, &["alerts", "instances", "4", "--output", "json"]);
    assert_success(&out);
    assert_eq!(
        serde_json::from_str::<Value>(&stdout(&out)).unwrap(),
        instances
    );
}

#[test]
fn alerts_errors_match_section_2_and_emit_json_errors_on_stderr() {
    let server = FakeServer::start(true);
    let home = signed_in("alerts-errors", &server);

    server.stub(
        "POST",
        "/api/v1/alerts",
        Stub::json(
            403,
            json!({"status": "error", "message": "No team you belong to has access to this source", "error_type": "AuthorizationError"}),
        ),
    );
    let mut cmd = home.logchef();
    cmd.args([
        "alerts",
        "create",
        "-f",
        "-",
        "-S",
        "2",
        "--allow-duplicate",
    ]);
    let out = run_with_stdin(cmd, &create_rule_body().to_string());
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("No team you belong to has access to this source"),
        "{}",
        stderr(&out)
    );

    server.stub(
        "POST",
        "/api/v1/alerts",
        Stub::json(
            403,
            json!({"status": "error", "message": "not allowed for this notification destination: you cannot use destination 9", "error_type": "AuthorizationError"}),
        ),
    );
    let mut cmd = home.logchef();
    cmd.args([
        "alerts",
        "create",
        "-f",
        "-",
        "-S",
        "2",
        "--allow-duplicate",
    ]);
    let out = run_with_stdin(cmd, &create_rule_body().to_string());
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("you cannot use destination 9"),
        "{}",
        stderr(&out)
    );

    server.stub(
        "PUT",
        "/api/v1/alerts/4",
        Stub::json(
            403,
            json!({"status": "error", "message": "Only the creator or a global admin can edit this alert", "error_type": "AuthorizationError"}),
        ),
    );
    let out = logchef(&home, &["alerts", "pause", "4"]);
    assert!(!out.status.success());
    let err = stderr(&out);
    assert!(
        err.contains(
            "Only the creator of alert rule 4 or a global admin can edit it. `logchef alerts get 4 --output json` shows created_by."
        ),
        "{err}"
    );
    assert!(!err.contains("logchef whoami"), "{err}");

    let out = logchef(&home, &["alerts", "pause", "4", "--output", "json"]);
    assert!(!out.status.success());
    assert_eq!(stdout(&out), "");
    let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
    assert_eq!(
        err_json,
        json!({
            "error": {
                "message": "Only the creator of alert rule 4 or a global admin can edit it. `logchef alerts get 4 --output json` shows created_by.",
                "status": 403,
                "error_type": "AuthorizationError"
            }
        })
    );

    server.stub(
        "PUT",
        "/api/v1/alerts/4",
        Stub::json(
            403,
            json!({"status": "error", "message": "API token does not have the required scope alerts:write", "error_type": "AuthorizationError"}),
        )
        .header(
            "WWW-Authenticate",
            r#"Bearer error="insufficient_scope", scope="alerts:write""#,
        ),
    );
    let out = logchef(&home, &["alerts", "pause", "4"]);
    assert!(!out.status.success());
    let err = stderr(&out);
    assert!(
        err.contains("API token does not have the required scope alerts:write. A token cannot gain scopes after it is created."),
        "{err}"
    );

    let oauth_home = TestHome::new("alerts-errors-oauth");
    let grant = server.issue_grant(false);
    oauth_home.write_config(&config_with(&server.url, json!({"oauth": grant})));
    let out = logchef(&oauth_home, &["alerts", "pause", "4"]);
    assert!(!out.status.success());
    let err = stderr(&out);
    assert!(
        err.contains("A `logchef auth` sign-in cannot hold the alerts:write scope. Pass an API token that has it with --token or LOGCHEF_AUTH_TOKEN."),
        "{err}"
    );

    server.stub(
        "PUT",
        "/api/v1/alerts/4",
        Stub::json(
            503,
            json!({"status": "error", "message": "Alerting is disabled on this server. Set alerts.enabled = true (or LOGCHEF_ALERTS__ENABLED=true) and restart to enable.", "error_type": "GeneralError"}),
        ),
    );
    let out = logchef(&home, &["alerts", "pause", "4"]);
    assert!(!out.status.success());
    let err = stderr(&out);
    assert!(
        err.contains("Alerting is disabled on this server. Set alerts.enabled = true (or LOGCHEF_ALERTS__ENABLED=true) and restart to enable."),
        "{err}"
    );
    assert!(!err.contains("→"), "{err}");

    let out = logchef(&home, &["alerts", "pause", "4", "--output", "json"]);
    assert!(!out.status.success());
    assert_eq!(stdout(&out), "");
    let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
    assert_eq!(err_json["error"]["status"], 503);
    assert_eq!(err_json["error"]["error_type"], "GeneralError");
}

fn silence_request() -> Value {
    json!({
        "alert_id": 4,
        "matchers": {"service": "api", "env": "prod"},
        "comment": "deploy window",
        "schedule_kind": "once",
        "starts_at": "2026-12-01T08:00:00Z",
        "ends_at": "2026-12-01T10:00:00Z"
    })
}

fn silence_response() -> Value {
    let mut s = silence_request();
    s["id"] = json!(3);
    s["source_id"] = json!(2);
    s["active"] = json!(false);
    s
}

#[test]
fn silences_create_update_delete_and_errors() {
    let server = FakeServer::start(false);
    server.stub(
        "POST",
        "/api/v1/alert-silences",
        Stub::data(silence_response()),
    );
    server.stub(
        "PUT",
        "/api/v1/alert-silences/3",
        Stub::data(silence_response()),
    );
    server.stub(
        "DELETE",
        "/api/v1/alert-silences/3",
        Stub::data(json!({"message": "Alert silence deleted"})),
    );
    let home = signed_in("silences-writes", &server);

    let mut bad = silence_request();
    bad["shedule_kind"] = json!("once");
    let mut cmd = home.logchef();
    cmd.args(["silences", "create", "-f", "-", "-S", "2"]);
    let out = run_with_stdin(cmd, &bad.to_string());
    assert!(!out.status.success());
    assert!(stderr(&out).contains("shedule_kind"), "{}", stderr(&out));
    assert!(
        server
            .requests_to("POST", "/api/v1/alert-silences")
            .is_empty()
    );

    let bad_weekly = json!({
        "comment": "deploys",
        "schedule_kind": "weekly",
        "weekly": {"weekdays": [1], "start": "22:00", "duration_mins": 60, "timezone": "UTC"}
    });
    let mut cmd = home.logchef();
    cmd.args(["silences", "create", "-f", "-", "-S", "2"]);
    let out = run_with_stdin(cmd, &bad_weekly.to_string());
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("weekly.duration_mins"),
        "{}",
        stderr(&out)
    );
    assert!(
        server
            .requests_to("POST", "/api/v1/alert-silences")
            .is_empty()
    );

    let mut cmd = home.logchef();
    cmd.args([
        "silences", "create", "-f", "-", "-S", "2", "--output", "json",
    ]);
    let out = run_with_stdin(cmd, &silence_request().to_string());
    assert_success(&out);
    let mut expected = silence_request();
    expected["source_id"] = json!(2);
    assert_eq!(
        server.requests_to("POST", "/api/v1/alert-silences")[0].json(),
        expected
    );
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(
        printed,
        json!({"action": "created", "id": 3, "saved": true, "silence": silence_response()})
    );

    let mut cmd = home.logchef();
    cmd.args(["silences", "update", "3", "-f", "-", "-S", "2"]);
    let out = run_with_stdin(cmd, &silence_response().to_string());
    assert_success(&out);
    assert!(
        stdout(&out).contains("Updated silence 3 on source 2."),
        "{}",
        stdout(&out)
    );
    let put_body = server.requests_to("PUT", "/api/v1/alert-silences/3")[0].json();
    assert_eq!(put_body, expected);

    let out = logchef(&home, &["silences", "delete", "3"]);
    assert!(!out.status.success());
    assert!(
        stderr(&out)
            .contains("Refusing to delete silence 3 without --yes: stdin is not a terminal."),
        "{}",
        stderr(&out)
    );
    assert!(
        server
            .requests_to("DELETE", "/api/v1/alert-silences/3")
            .is_empty()
    );

    let out = logchef(
        &home,
        &["silences", "delete", "3", "--yes", "--output", "json"],
    );
    assert_success(&out);
    assert_eq!(
        server
            .requests_to("DELETE", "/api/v1/alert-silences/3")
            .len(),
        1
    );
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(
        printed,
        json!({"action": "deleted", "id": 3, "saved": true, "silence": null})
    );

    server.stub(
        "DELETE",
        "/api/v1/alert-silences/3",
        Stub::json(
            403,
            json!({"status": "error", "message": "only the creator of a silence or a global admin can change it", "error_type": "AuthorizationError"}),
        ),
    );
    let out = logchef(&home, &["silences", "delete", "3", "--yes"]);
    assert!(!out.status.success());
    let err = stderr(&out);
    assert!(
        err.contains("only the creator of a silence or a global admin can change it"),
        "{err}"
    );
    assert!(!err.contains("logchef whoami"), "{err}");

    let out = logchef(
        &home,
        &["silences", "delete", "3", "--yes", "--output", "json"],
    );
    assert!(!out.status.success());
    assert_eq!(stdout(&out), "");
    let err_json: Value = serde_json::from_str(&stderr(&out)).unwrap();
    assert_eq!(
        err_json,
        json!({
            "error": {
                "message": "only the creator of a silence or a global admin can change it",
                "status": 403,
                "error_type": "AuthorizationError"
            }
        })
    );
}
