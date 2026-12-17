//! Output version 2 agent contract, deterministic exit codes, `--id`/`--name`
//! identifier disambiguation, `collections` deprecation notice, stream
//! discipline, and output version 1 backward compatibility through the real
//! `logchef` binary.
#![cfg(target_os = "linux")]

mod common;

use std::io::{BufRead, BufReader, Read, Write};
use std::net::TcpListener;

use common::*;
use serde_json::{Value, json};

fn signed_in(name: &str, server_url: &str) -> TestHome {
    let home = TestHome::new(name);
    let mut config = config_with(server_url, json!({"token": PAT}));
    config["contexts"]["test"]["defaults"]["timezone"] = json!("UTC");
    home.write_config(&config);
    home
}

fn logchef(home: &TestHome, args: &[&str]) -> std::process::Output {
    let mut cmd = home.logchef();
    cmd.args(args);
    run(cmd)
}

fn logchef_env(home: &TestHome, env: &[(&str, &str)], args: &[&str]) -> std::process::Output {
    let mut cmd = home.logchef();
    for (k, v) in env {
        cmd.env(k, v);
    }
    cmd.args(args);
    run(cmd)
}

fn exit_code(out: &std::process::Output) -> i32 {
    out.status.code().expect("process terminated by signal")
}

fn sample_alert(id: i64, name: &str) -> Value {
    json!({
        "id": id, "source_id": 2, "name": name, "query_language": "logchefql",
        "editor_mode": "condition", "query": "", "condition_json": "status>=500",
        "lookback_seconds": 300, "threshold_operator": "gt", "threshold_value": 10,
        "frequency_seconds": 60, "severity": "critical", "destination_ids": [3],
        "group_by": ["service"], "no_data_policy": "ok", "notify_on_resolve": true,
        "is_active": true, "last_state": "ok", "created_at": "2026-11-01T00:00:00Z",
        "updated_at": "2026-11-01T00:00:00Z",
        "instance_counts": {"firing": 0, "no_data": 0, "ok": 1}
    })
}

fn sample_silence(id: i64) -> Value {
    json!({
        "id": id,
        "source_id": 2,
        "matchers": {"service": "payments"},
        "schedule_kind": "once",
        "starts_at": "2026-11-01T00:00:00Z",
        "ends_at": "2026-11-02T00:00:00Z",
        "comment": "deploy window",
        "active": true,
        "created_at": "2026-11-01T00:00:00Z",
        "updated_at": "2026-11-01T00:00:00Z"
    })
}

fn sample_audit_event(id: &str, action: &str) -> Value {
    json!({
        "id": id,
        "occurred_at": "2026-11-01T12:00:00Z",
        "action": action,
        "outcome": "success",
        "reason": "",
        "actor_type": "user",
        "actor_id": 1,
        "actor_label": "admin@example.com",
        "auth_method": "api_token",
        "credential_id": "tok_1",
        "client_id": "",
        "target_type": "source",
        "target_id": "2",
        "target_label": "app-logs",
        "team_id": 1,
        "source_id": 2,
        "ip": "127.0.0.1",
        "user_agent": "logchef-cli",
        "http_method": "PUT",
        "route": "/api/v1/teams/1/sources/2",
        "status": 200,
        "changes": {},
        "detail": {}
    })
}

/// Minimal scripted HTTP server for endpoints whose replies depend on query
/// parameters (such as cursor-paginated `audit list --all`).
fn start_scripted_server(
    handler: impl Fn(&str, &str) -> (u16, Value) + Send + Sync + 'static,
) -> String {
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let url = format!("http://127.0.0.1:{}", listener.local_addr().unwrap().port());
    let handler = std::sync::Arc::new(handler);
    std::thread::spawn(move || {
        for mut stream in listener.incoming().map_while(Result::ok) {
            let handler = std::sync::Arc::clone(&handler);
            std::thread::spawn(move || {
                let mut reader = BufReader::new(stream.try_clone().unwrap());
                let mut line = String::new();
                if reader.read_line(&mut line).unwrap_or(0) == 0 {
                    return;
                }
                let mut parts = line.split_whitespace();
                let method = parts.next().unwrap_or("").to_string();
                let path = parts.next().unwrap_or("").to_string();
                let mut content_len: usize = 0;
                loop {
                    let mut h = String::new();
                    if reader.read_line(&mut h).unwrap_or(0) == 0 || h.trim().is_empty() {
                        break;
                    }
                    if let Some((k, v)) = h.split_once(':')
                        && k.trim().eq_ignore_ascii_case("content-length")
                    {
                        content_len = v.trim().parse().unwrap_or(0);
                    }
                }
                if content_len > 0 {
                    let mut sink = vec![0u8; content_len];
                    let _ = reader.read_exact(&mut sink);
                }
                let (status, body) = handler(&method, &path);
                let payload = body.to_string();
                let _ = write!(
                    stream,
                    "HTTP/1.1 {status} OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{payload}",
                    payload.len()
                );
            });
        }
    });
    url
}

#[test]
fn v1_default_keeps_audit_bare_array_write_shapes_and_stderr_errors() {
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/admin/audit-events",
        Stub::data(json!({
            "events": [sample_audit_event("evt-1", "source.update")],
            "next_cursor": "cur-2"
        })),
    );
    server.stub("GET", "/api/v1/alerts", Stub::data(json!([])));
    server.stub(
        "POST",
        "/api/v1/alerts",
        Stub::data(sample_alert(4, "5xx burst")),
    );
    server.stub(
        "POST",
        "/api/v1/alert-silences",
        Stub::data(sample_silence(3)),
    );
    server.stub(
        "GET",
        "/api/v1/alerts/999",
        Stub::json(
            404,
            json!({"status": "error", "error_type": "NotFoundError", "message": "alert not found"}),
        ),
    );

    let home = signed_in("v1-compat", &server.url);

    // audit list --output json stays a bare JSON array under v1 (default and explicit --output-version 1).
    let out = logchef(
        &home,
        &["audit", "list", "--limit", "1", "--output", "json"],
    );
    assert_success(&out);
    let parsed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert!(
        parsed.is_array(),
        "v1 audit list must stay a bare array: {parsed}"
    );
    assert_eq!(parsed.as_array().unwrap().len(), 1);
    assert!(
        stderr(&out).is_empty(),
        "unexpected stderr: {}",
        stderr(&out)
    );

    // --output-version 1 overrides LOGCHEF_OUTPUT_VERSION=2.
    let out = logchef_env(
        &home,
        &[("LOGCHEF_OUTPUT_VERSION", "2")],
        &[
            "--output-version",
            "1",
            "audit",
            "list",
            "--limit",
            "1",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let parsed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert!(parsed.is_array(), "flag must override env: {parsed}");

    // P1 alert create JSON stays {"action","id","saved","alert"}.
    let alert_file = home.root.join("alert.json");
    std::fs::write(
        &alert_file,
        json!({
            "name": "5xx burst",
            "query_language": "logchefql",
            "editor_mode": "condition",
            "condition_json": "status>=500",
            "lookback_seconds": 300,
            "threshold_operator": "gt",
            "threshold_value": 10,
            "frequency_seconds": 60
        })
        .to_string(),
    )
    .unwrap();
    let out = logchef(
        &home,
        &[
            "alerts",
            "create",
            "-f",
            alert_file.to_str().unwrap(),
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let created: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(created["action"], "created");
    assert_eq!(created["id"], 4);
    assert_eq!(created["saved"], true);
    assert!(created.get("alert").is_some());
    assert!(created.get("dry_run").is_none());

    // P1 silence create JSON stays {"action","id","saved","silence"}.
    let silence_file = home.root.join("silence.json");
    std::fs::write(
        &silence_file,
        json!({
            "matchers": {"service": "payments"},
            "schedule_kind": "once",
            "starts_at": "2026-11-01T00:00:00Z",
            "ends_at": "2026-11-02T00:00:00Z",
            "comment": "deploy window"
        })
        .to_string(),
    )
    .unwrap();
    let out = logchef(
        &home,
        &[
            "silences",
            "create",
            "-f",
            silence_file.to_str().unwrap(),
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let created_silence: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(created_silence["action"], "created");
    assert_eq!(created_silence["id"], 3);
    assert_eq!(created_silence["saved"], true);
    assert!(created_silence.get("silence").is_some());
    assert!(created_silence.get("dry_run").is_none());

    // v1 error goes to stderr as JSON and exits 1 (NOT 5), with empty stdout.
    let out = logchef(&home, &["alerts", "get", "999", "--output", "json"]);
    assert_eq!(exit_code(&out), 1);
    assert!(
        stdout(&out).is_empty(),
        "v1 error leaked to stdout: {}",
        stdout(&out)
    );
    let err_json: Value = serde_json::from_str(stderr(&out).trim()).unwrap();
    assert_eq!(err_json["error"]["status"], 404);
    assert_eq!(err_json["error"]["error_type"], "NotFoundError");
}

#[test]
fn v2_audit_list_paged_envelope_cursor_and_all() {
    let url = start_scripted_server(|_method, path| {
        if path.contains("cursor=cur-2") {
            (
                200,
                json!({
                    "status": "success",
                    "data": {
                        "events": [sample_audit_event("evt-2", "alert.create")],
                        "next_cursor": ""
                    }
                }),
            )
        } else {
            (
                200,
                json!({
                    "status": "success",
                    "data": {
                        "events": [sample_audit_event("evt-1", "source.update")],
                        "next_cursor": "cur-2"
                    }
                }),
            )
        }
    });
    let home = signed_in("v2-audit-paged", &url);

    // Page 1 via --output-version 2
    let out = logchef(
        &home,
        &[
            "--output-version",
            "2",
            "audit",
            "list",
            "--limit",
            "1",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    assert!(stderr(&out).is_empty());
    let page1: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(page1["items"].as_array().unwrap().len(), 1);
    assert_eq!(page1["items"][0]["id"], "evt-1");
    assert_eq!(page1["next_cursor"], "cur-2");

    // Page 2 via LOGCHEF_OUTPUT_VERSION=2 and --cursor
    let out = logchef_env(
        &home,
        &[("LOGCHEF_OUTPUT_VERSION", "2")],
        &[
            "audit", "list", "--limit", "1", "--cursor", "cur-2", "--output", "json",
        ],
    );
    assert_success(&out);
    assert!(stderr(&out).is_empty());
    let page2: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(page2["items"].as_array().unwrap().len(), 1);
    assert_eq!(page2["items"][0]["id"], "evt-2");
    assert!(
        page2["next_cursor"].is_null(),
        "last page next_cursor must be null: {page2}"
    );

    // --all walks all pages and sets next_cursor to null
    let out = logchef_env(
        &home,
        &[("LOGCHEF_OUTPUT_VERSION", "2")],
        &["audit", "list", "--all", "--output", "json"],
    );
    assert_success(&out);
    assert!(stderr(&out).is_empty());
    let all: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(all["items"].as_array().unwrap().len(), 2);
    assert_eq!(all["items"][0]["id"], "evt-1");
    assert_eq!(all["items"][1]["id"], "evt-2");
    assert!(all["next_cursor"].is_null());
}

#[test]
fn v2_write_envelopes_for_alerts_and_silences() {
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/meta",
        Stub::data(json!({
            "version": "2.9.0",
            "capabilities": {"alert_dry_run": true}
        })),
    );
    server.stub(
        "GET",
        "/api/v1/alerts",
        Stub::data(json!([sample_alert(4, "existing-rule")])),
    );
    server.stub(
        "GET",
        "/api/v1/alerts/4",
        Stub::data(sample_alert(4, "existing-rule")),
    );
    server.stub(
        "POST",
        "/api/v1/alerts",
        Stub::data(sample_alert(5, "new-rule")),
    );
    server.stub(
        "POST",
        "/api/v1/alerts/preview",
        Stub::data(json!({
            "dry_run": true,
            "alert": sample_alert(0, "new-rule"),
            "group_by_changed": false
        })),
    );
    server.stub(
        "POST",
        "/api/v1/alerts/test",
        Stub::data(json!({
            "value": 12,
            "threshold_met": true,
            "execution_time_ms": 5,
            "rows_returned": 1,
            "warnings": ["1 group had no data"],
            "groups_total": 1,
            "no_data": false,
            "samples": []
        })),
    );
    let mut updated_alert = sample_alert(4, "existing-rule");
    updated_alert["threshold_value"] = json!(25);
    updated_alert["group_by"] = json!(["service", "host"]);
    server.stub("PUT", "/api/v1/alerts/4", Stub::data(updated_alert.clone()));
    server.stub(
        "PUT",
        "/api/v1/alerts/4/preview",
        Stub::data(json!({
            "dry_run": true,
            "alert": updated_alert,
            "group_by_changed": true
        })),
    );
    server.stub("DELETE", "/api/v1/alerts/4", Stub::data(json!({})));
    server.stub(
        "POST",
        "/api/v1/alerts/4/resolve",
        Stub::data(json!({"resolved_count": 2, "notified": true})),
    );
    server.stub(
        "POST",
        "/api/v1/alert-silences",
        Stub::data(sample_silence(3)),
    );
    server.stub(
        "PUT",
        "/api/v1/alert-silences/3",
        Stub::data(sample_silence(3)),
    );
    server.stub("DELETE", "/api/v1/alert-silences/3", Stub::data(json!({})));

    let home = signed_in("v2-writes", &server.url);
    let new_rule_file = home.root.join("new-rule.json");
    std::fs::write(
        &new_rule_file,
        json!({
            "name": "new-rule",
            "query_language": "logchefql",
            "editor_mode": "condition",
            "condition_json": "status>=500",
            "lookback_seconds": 300,
            "threshold_operator": "gt",
            "threshold_value": 10,
            "frequency_seconds": 60
        })
        .to_string(),
    )
    .unwrap();
    let existing_rule_file = home.root.join("existing-rule.json");
    std::fs::write(
        &existing_rule_file,
        json!({
            "name": "existing-rule",
            "query_language": "logchefql",
            "editor_mode": "condition",
            "condition_json": "status>=500",
            "lookback_seconds": 300,
            "threshold_operator": "gt",
            "threshold_value": 10,
            "frequency_seconds": 60
        })
        .to_string(),
    )
    .unwrap();
    let patch_file = home.root.join("patch.json");
    std::fs::write(
        &patch_file,
        json!({"threshold_value": 25, "group_by": ["service", "host"]}).to_string(),
    )
    .unwrap();
    let silence_file = home.root.join("silence.json");
    std::fs::write(
        &silence_file,
        json!({
            "matchers": {"service": "payments"},
            "schedule_kind": "once",
            "starts_at": "2026-11-01T00:00:00Z",
            "ends_at": "2026-11-02T00:00:00Z",
            "comment": "deploy window"
        })
        .to_string(),
    )
    .unwrap();

    let v2 = &[("LOGCHEF_OUTPUT_VERSION", "2")];

    // alerts create
    let out = logchef_env(
        &home,
        v2,
        &[
            "alerts",
            "create",
            "-f",
            new_rule_file.to_str().unwrap(),
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "created");
    assert_eq!(body["dry_run"], false);
    assert_eq!(body["data"]["id"], 5);
    assert!(body.get("changes").is_none());

    // alerts create --if-not-exists -> unchanged
    let out = logchef_env(
        &home,
        v2,
        &[
            "alerts",
            "create",
            "-f",
            existing_rule_file.to_str().unwrap(),
            "-S",
            "2",
            "--if-not-exists",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "unchanged");
    assert_eq!(body["dry_run"], false);
    assert_eq!(body["data"]["id"], 4);

    // alerts create --dry-run (warnings go to stderr, silenced by --quiet; stdout is pure JSON)
    let out = logchef_env(
        &home,
        v2,
        &[
            "--quiet",
            "alerts",
            "create",
            "-f",
            new_rule_file.to_str().unwrap(),
            "-S",
            "2",
            "--dry-run",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    assert!(
        stderr(&out).is_empty(),
        "--quiet must silence dry-run warnings: {}",
        stderr(&out)
    );
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "created");
    assert_eq!(body["dry_run"], true);
    assert_eq!(body["data"]["name"], "new-rule");
    assert_eq!(body["data"]["group_by_changed"], false);
    assert!(body["data"].get("alert").is_none());
    assert!(body["data"].get("test").is_none());
    assert_eq!(body["preview"]["value"], 12);
    assert_eq!(body["preview"]["threshold_met"], true);

    // alerts update includes changes diff on real updates
    let out = logchef_env(
        &home,
        v2,
        &[
            "alerts",
            "update",
            "4",
            "-f",
            patch_file.to_str().unwrap(),
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "updated");
    assert_eq!(body["dry_run"], false);
    assert_eq!(body["data"]["threshold_value"], 25);
    assert_eq!(body["changes"]["threshold_value"]["from"], 10);
    assert_eq!(body["changes"]["threshold_value"]["to"], 25);
    assert!(body.get("preview").is_none());

    // alerts update --dry-run puts resource + group_by_changed in data, diff in changes, test in preview
    let out = logchef_env(
        &home,
        v2,
        &[
            "--quiet",
            "alerts",
            "update",
            "4",
            "-f",
            patch_file.to_str().unwrap(),
            "--dry-run",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    assert!(stderr(&out).is_empty());
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "updated");
    assert_eq!(body["dry_run"], true);
    assert_eq!(body["data"]["id"], 4);
    assert_eq!(body["data"]["threshold_value"], 25);
    assert_eq!(body["data"]["group_by_changed"], true);
    assert!(body["data"].get("alert").is_none());
    assert_eq!(body["changes"]["threshold_value"]["from"], 10);
    assert_eq!(body["changes"]["threshold_value"]["to"], 25);
    assert_eq!(body["preview"]["value"], 12);

    // alerts update --dry-run with empty diff -> unchanged (changes omitted)
    server.stub(
        "PUT",
        "/api/v1/alerts/4/preview",
        Stub::data(json!({
            "dry_run": true,
            "alert": sample_alert(4, "existing-rule"),
            "group_by_changed": false
        })),
    );
    let noop_patch_file = home.root.join("noop-patch.json");
    std::fs::write(&noop_patch_file, json!({"threshold_value": 10}).to_string()).unwrap();
    let out = logchef_env(
        &home,
        v2,
        &[
            "--quiet",
            "alerts",
            "update",
            "4",
            "-f",
            noop_patch_file.to_str().unwrap(),
            "--dry-run",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "unchanged");
    assert_eq!(body["dry_run"], true);
    assert!(body.get("changes").is_none());
    assert_eq!(body["data"]["id"], 4);

    // alerts pause on active rule -> updated with is_active change
    let mut paused_alert = sample_alert(4, "existing-rule");
    paused_alert["is_active"] = json!(false);
    server.stub("PUT", "/api/v1/alerts/4", Stub::data(paused_alert.clone()));
    let out = logchef_env(&home, v2, &["alerts", "pause", "4", "--output", "json"]);
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "updated");
    assert_eq!(body["dry_run"], false);
    assert_eq!(body["data"]["id"], 4);
    assert_eq!(body["changes"]["is_active"]["from"], true);
    assert_eq!(body["changes"]["is_active"]["to"], false);

    // no-op pause (already paused) -> unchanged
    server.stub("GET", "/api/v1/alerts/4", Stub::data(paused_alert.clone()));
    let out = logchef_env(&home, v2, &["alerts", "pause", "4", "--output", "json"]);
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "unchanged");
    assert!(body.get("changes").is_none());

    // no-op resume (already active) -> unchanged
    server.stub(
        "GET",
        "/api/v1/alerts/4",
        Stub::data(sample_alert(4, "existing-rule")),
    );
    server.stub(
        "PUT",
        "/api/v1/alerts/4",
        Stub::data(sample_alert(4, "existing-rule")),
    );
    let out = logchef_env(&home, v2, &["alerts", "resume", "4", "--output", "json"]);
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "unchanged");
    assert!(body.get("changes").is_none());

    // alerts delete --yes -> deleted with full alert resource in data
    let out = logchef_env(
        &home,
        v2,
        &["alerts", "delete", "4", "--yes", "--output", "json"],
    );
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "deleted");
    assert_eq!(body["dry_run"], false);
    assert_eq!(body["data"]["id"], 4);
    assert_eq!(body["data"]["name"], "existing-rule");

    // alerts resolve -> updated with alert resource in data
    let out = logchef_env(&home, v2, &["alerts", "resolve", "4", "--output", "json"]);
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "updated");
    assert_eq!(body["dry_run"], false);
    assert_eq!(body["data"]["id"], 4);
    assert_eq!(body["data"]["name"], "existing-rule");

    // silences create / update (with diff) / no-op update / delete
    let out = logchef_env(
        &home,
        v2,
        &[
            "silences",
            "create",
            "-f",
            silence_file.to_str().unwrap(),
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "created");
    assert_eq!(body["dry_run"], false);
    assert_eq!(body["data"]["id"], 3);

    let mut updated_silence = sample_silence(3);
    updated_silence["comment"] = json!("extended deploy window");
    server.stub(
        "GET",
        "/api/v1/alert-silences",
        Stub::data(json!([sample_silence(3)])),
    );
    server.stub(
        "PUT",
        "/api/v1/alert-silences/3",
        Stub::data(updated_silence.clone()),
    );
    let out = logchef_env(
        &home,
        v2,
        &[
            "silences",
            "update",
            "3",
            "-f",
            silence_file.to_str().unwrap(),
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "updated");
    assert_eq!(body["dry_run"], false);
    assert_eq!(body["data"]["id"], 3);
    assert_eq!(body["changes"]["comment"]["from"], "deploy window");
    assert_eq!(body["changes"]["comment"]["to"], "extended deploy window");

    // no-op silence update -> unchanged
    server.stub(
        "PUT",
        "/api/v1/alert-silences/3",
        Stub::data(sample_silence(3)),
    );
    let out = logchef_env(
        &home,
        v2,
        &[
            "silences",
            "update",
            "3",
            "-f",
            silence_file.to_str().unwrap(),
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "unchanged");
    assert!(body.get("changes").is_none());

    let out = logchef_env(
        &home,
        v2,
        &["silences", "delete", "3", "--yes", "--output", "json"],
    );
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["action"], "deleted");
    assert_eq!(body["dry_run"], false);
    assert_eq!(body["data"]["id"], 3);
}

#[test]
fn v2_exit_codes_for_http_statuses_approvals_and_local_failures() {
    let server = FakeServer::start(false);
    let home = signed_in("v2-exit-codes", &server.url);
    let v2 = &[("LOGCHEF_OUTPUT_VERSION", "2")];

    // Exit 0: success
    server.stub(
        "GET",
        "/api/v1/me/teams",
        Stub::data(json!([{"id": 1, "name": "platform"}])),
    );
    let out = logchef_env(&home, v2, &["teams", "--output", "json"]);
    assert_eq!(exit_code(&out), 0);
    assert!(stderr(&out).is_empty());

    // Exit 2: clap usage error
    let out = logchef_env(&home, v2, &["teams", "--no-such-flag"]);
    assert_eq!(exit_code(&out), 2);

    // Empty LOGCHEF_OUTPUT_VERSION= is treated as unset (v1), not exit 2.
    let out = logchef_env(
        &home,
        &[("LOGCHEF_OUTPUT_VERSION", "")],
        &["teams", "--output", "json"],
    );
    assert_eq!(exit_code(&out), 0);

    // Exit 2: invalid --output-version value
    let out = logchef(&home, &["--output-version", "3", "teams"]);
    assert_eq!(exit_code(&out), 2);

    // HTTP status matrix: 401->3, 403->4, 404->5, 408->8, 409->6, 400->7, 422->7, 429->8, 503->8
    let cases = [
        (401u16, "AuthenticationError", "token expired", 3i32, false),
        (403, "AuthorizationError", "forbidden", 4, false),
        (403, "insufficient_scope", "missing alerts:read", 4, false),
        (
            403,
            "ManagedResourceError",
            "managed by provisioning",
            4,
            false,
        ),
        (
            403,
            "session_required",
            "requires browser session",
            3,
            false,
        ),
        (404, "NotFoundError", "alert not found", 5, false),
        (408, "GeneralError", "request timeout", 8, true),
        (409, "ConflictError", "duplicate name", 6, false),
        (400, "ValidationError", "bad filter", 7, false),
        (422, "ValidationError", "invalid field", 7, false),
        (429, "GeneralError", "too many requests", 8, true),
        (
            503,
            "ExternalServiceError",
            "audit storage unavailable",
            8,
            true,
        ),
    ];

    for (status, err_type, msg, expected_code, expected_retryable) in cases {
        server.stub(
            "GET",
            "/api/v1/alerts/42",
            Stub::json(
                status,
                json!({"status": "error", "error_type": err_type, "message": msg}),
            ),
        );
        let out = logchef_env(&home, v2, &["alerts", "get", "42", "--output", "json"]);
        assert_eq!(
            exit_code(&out),
            expected_code,
            "status={status} error_type={err_type} stdout={} stderr={}",
            stdout(&out),
            stderr(&out)
        );
        let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap_or_else(|e| {
            panic!(
                "stdout not valid JSON for {status}/{err_type}: {e}\nstdout={}",
                stdout(&out)
            )
        });
        assert_eq!(err_json["error"]["status"], status);
        assert_eq!(err_json["error"]["error_type"], err_type);
        assert_eq!(err_json["error"]["retryable"], expected_retryable);
        assert!(
            stderr(&out).contains("Error:"),
            "expected human summary on stderr for {status}/{err_type}, got: {}",
            stderr(&out)
        );
    }

    // outbound_approval_required (403 -> exit 4, retryable: false, browser/API-token hint, no --approval)
    server.stub(
        "GET",
        "/api/v1/alerts/42",
        Stub::json(
            403,
            json!({
                "status": "error",
                "error_type": "outbound_approval_required",
                "message": "Attaching an outside destination is not allowed for OAuth sign-ins."
            }),
        ),
    );
    let out = logchef_env(&home, v2, &["alerts", "get", "42", "--output", "json"]);
    assert_eq!(exit_code(&out), 4);
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(
        err_json["error"]["error_type"],
        "outbound_approval_required"
    );
    assert_eq!(err_json["error"]["retryable"], false);
    let hint = err_json["error"]["hint"].as_str().unwrap_or("");
    assert!(
        hint.contains("outside") && hint.contains("browser session") && hint.contains("API token"),
        "expected outbound browser/API-token hint: {err_json}"
    );
    assert!(!hint.contains("--approval"), "{err_json}");

    // Local I/O error (missing request file) -> exit 1 (unexpected_error)
    let missing_file = home.root.join("does-not-exist.json");
    let out = logchef_env(
        &home,
        v2,
        &[
            "alerts",
            "create",
            "-f",
            missing_file.to_str().unwrap(),
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_eq!(exit_code(&out), 1);
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "unexpected_error");
    assert_eq!(err_json["error"]["retryable"], false);

    // v2 errors on machine-readable formats json-flat, csv, and msg emit JSON error on stdout
    server.stub(
        "GET",
        "/api/v1/teams/1/sources/2",
        Stub::json(
            404,
            json!({"status": "error", "error_type": "NotFoundError", "message": "source not found"}),
        ),
    );
    for fmt in ["json-flat", "csv", "msg"] {
        let out = logchef_env(
            &home,
            v2,
            &["sql", "SELECT 1", "-t", "1", "-S", "2", "--output", fmt],
        );
        assert_eq!(exit_code(&out), 5, "fmt={fmt}");
        let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap_or_else(|e| {
            panic!(
                "stdout not JSON for --output {fmt}: {e}\nstdout={}",
                stdout(&out)
            )
        });
        assert_eq!(err_json["error"]["status"], 404, "fmt={fmt}");
        assert_eq!(
            err_json["error"]["error_type"], "NotFoundError",
            "fmt={fmt}"
        );
    }

    // audit list 403 -> exit 4 under v2, exit 1 with legacy local JSON under v1
    server.stub(
        "GET",
        "/api/v1/admin/audit-events",
        Stub::json(
            403,
            json!({"status": "error", "error_type": "insufficient_scope", "message": "needs audit:read"}),
        ),
    );
    let out_v2 = logchef_env(&home, v2, &["audit", "list", "--output", "json"]);
    assert_eq!(exit_code(&out_v2), 4);
    let err_v2: Value = serde_json::from_str(&stdout(&out_v2)).unwrap();
    assert_eq!(err_v2["error"]["status"], 403);
    assert_eq!(err_v2["error"]["error_type"], "insufficient_scope");

    let out_v1 = logchef(&home, &["audit", "list", "--output", "json"]);
    assert_eq!(exit_code(&out_v1), 1);
    assert!(stdout(&out_v1).is_empty());
    let err_v1: Value = serde_json::from_str(stderr(&out_v1).trim()).unwrap();
    assert!(err_v1["error"]["status"].is_null());
    assert_eq!(err_v1["error"]["error_type"], "invalid_input");

    // Local invalid JSON file -> exit 7
    let bad_file = home.root.join("bad.json");
    std::fs::write(&bad_file, "{ not valid json").unwrap();
    let out = logchef_env(
        &home,
        v2,
        &[
            "alerts",
            "create",
            "-f",
            bad_file.to_str().unwrap(),
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_eq!(exit_code(&out), 7);
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "invalid_input");

    // Missing config / auth -> exit 3
    let unauthed = TestHome::new("v2-unauthed");
    let out = logchef_env(&unauthed, v2, &["teams", "--output", "json"]);
    assert_eq!(exit_code(&out), 3);
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "auth_required");

    // Unreadable / malformed server response -> exit 1 (unexpected_error)
    server.stub("GET", "/api/v1/me/teams", Stub::data(json!("not-an-array")));
    let out = logchef_env(&home, v2, &["teams", "--output", "json"]);
    assert_eq!(exit_code(&out), 1);
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "unexpected_error");
    assert_eq!(err_json["error"]["retryable"], false);

    // Unreachable server (connection refused) -> exit 8, retryable: true
    let dead_port = {
        let l = TcpListener::bind("127.0.0.1:0").unwrap();
        l.local_addr().unwrap().port()
    };
    let dead_home = signed_in("v2-dead-server", &format!("http://127.0.0.1:{dead_port}"));
    let out = logchef_env(&dead_home, v2, &["teams", "--output", "json"]);
    assert_eq!(exit_code(&out), 8);
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "network_error");
    assert_eq!(err_json["error"]["retryable"], true);
}

#[test]
fn v2_identifier_flags_zero_match_and_ambiguous_name() {
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/alerts",
        Stub::data(json!([
            sample_alert(99, "404"),
            sample_alert(10, "dup"),
            sample_alert(20, "dup"),
        ])),
    );
    server.stub(
        "GET",
        "/api/v1/alerts/99",
        Stub::data(sample_alert(99, "404")),
    );
    server.stub(
        "GET",
        "/api/v1/alerts/404",
        Stub::json(
            404,
            json!({"status": "error", "error_type": "NotFoundError", "message": "alert 404 not found"}),
        ),
    );
    let home = signed_in("v2-identifiers", &server.url);
    let v2 = &[("LOGCHEF_OUTPUT_VERSION", "2")];

    // Bare "404" resolves as numeric ID 404 (hits /api/v1/alerts/404 -> 404 -> exit 5)
    let out = logchef_env(&home, v2, &["alerts", "get", "404", "--output", "json"]);
    assert_eq!(exit_code(&out), 5);
    assert_eq!(server.requests_to("GET", "/api/v1/alerts/404").len(), 1);

    // --name 404 forces name lookup and resolves to alert ID 99
    let out = logchef_env(
        &home,
        v2,
        &["alerts", "get", "--name", "404", "--output", "json"],
    );
    assert_success(&out);
    assert!(stderr(&out).is_empty());
    let alert: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(alert["id"], 99);
    assert_eq!(alert["name"], "404");

    // --id 99 skips listing alerts and goes straight to /api/v1/alerts/99
    let before = server.requests_to("GET", "/api/v1/alerts").len();
    let out = logchef_env(
        &home,
        v2,
        &["alerts", "get", "--id", "99", "--output", "json"],
    );
    assert_success(&out);
    assert_eq!(server.requests_to("GET", "/api/v1/alerts").len(), before);

    // --id with non-numeric input exits 7
    let out = logchef_env(
        &home,
        v2,
        &["alerts", "get", "--id", "not-a-num", "--output", "json"],
    );
    assert_eq!(exit_code(&out), 7);
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "invalid_input");

    // --id and --name together conflict (clap exits 2)
    let out = logchef_env(&home, v2, &["alerts", "get", "--id", "--name", "99"]);
    assert_eq!(exit_code(&out), 2);

    // Zero matches -> exit 5
    let out = logchef_env(
        &home,
        v2,
        &[
            "alerts",
            "get",
            "--name",
            "missing-alert",
            "--output",
            "json",
        ],
    );
    assert_eq!(exit_code(&out), 5);
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "not_found");

    // Multiple matches -> exit 6 and lists candidates with their IDs
    let out = logchef_env(
        &home,
        v2,
        &["alerts", "get", "--name", "dup", "--output", "json"],
    );
    assert_eq!(exit_code(&out), 6);
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "ambiguous_identifier");
    assert_eq!(
        err_json["error"]["candidates"],
        json!([{"id": 10, "name": "dup"}, {"id": 20, "name": "dup"}])
    );
    assert!(
        err_json["error"]["message"]
            .as_str()
            .unwrap()
            .contains("10 (dup)")
            && err_json["error"]["message"]
                .as_str()
                .unwrap()
                .contains("20 (dup)")
    );
}

#[test]
fn collections_deprecation_notice_and_stream_discipline() {
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/saved-queries",
        Stub::data(json!([
            {
                "id": 7,
                "name": "Error burst",
                "description": "5xx logs",
                "created_from_team_id": 1,
                "source_id": 2,
                "query_language": "logchefql",
                "editor_mode": "visual",
                "query_content": "status>=500"
            }
        ])),
    );
    server.stub("GET", "/api/v1/me/teams", Stub::data(json!([])));
    let home = signed_in("collections-deprecation", &server.url);
    let v2 = &[("LOGCHEF_OUTPUT_VERSION", "2")];

    // Legacy `collections` emits deprecation notice on stderr pointing to `saved-queries`,
    // and never leaks it into stdout JSON.
    let out = logchef_env(
        &home,
        v2,
        &["collections", "-t", "1", "-S", "2", "--output", "json"],
    );
    assert_success(&out);
    let err_text = stderr(&out);
    assert!(
        err_text.to_ascii_lowercase().contains("deprecated") && err_text.contains("saved-queries"),
        "expected deprecation notice on stderr, got: {err_text:?}"
    );
    let stdout_text = stdout(&out);
    assert!(
        !stdout_text.to_ascii_lowercase().contains("deprecated"),
        "deprecation notice leaked into stdout: {stdout_text}"
    );
    let rows: Value = serde_json::from_str(&stdout_text).unwrap();
    assert_eq!(rows.as_array().unwrap().len(), 1);
    assert_eq!(rows[0]["name"], "Error burst");

    // --quiet silences the deprecation notice on stderr completely while stdout stays valid JSON.
    let out = logchef_env(
        &home,
        v2,
        &[
            "--quiet",
            "collections",
            "-t",
            "1",
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    assert!(
        stderr(&out).is_empty(),
        "--quiet must silence deprecation notice, got: {:?}",
        stderr(&out)
    );
    let rows: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(rows.as_array().unwrap().len(), 1);

    // Empty `teams --output json` emits valid JSON `[]` under v2 (no human message in stdout),
    // while v1 keeps its existing text behavior.
    let out_v2 = logchef_env(&home, v2, &["teams", "--output", "json"]);
    assert_success(&out_v2);
    assert_eq!(
        serde_json::from_str::<Value>(&stdout(&out_v2)).unwrap(),
        json!([])
    );
    assert!(stderr(&out_v2).is_empty());

    let out_v1 = logchef(&home, &["teams", "--output", "json"]);
    assert_success(&out_v1);
    assert_eq!(stdout(&out_v1), "No teams available.\n");
}

#[test]
fn v1_and_v2_ambiguous_team_and_source_resolution_across_cache_hits() {
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/me/teams",
        Stub::data(json!([
            {"id": 1, "name": "Prod"},
            {"id": 2, "name": "prod"}
        ])),
    );
    server.stub(
        "GET",
        "/api/v1/teams/1/sources",
        Stub::data(json!([
            {
                "id": 10,
                "name": "App",
                "source_type": "clickhouse",
                "connection": {"database": "logs", "table_name": "app_a"},
                "is_connected": true
            },
            {
                "id": 11,
                "name": "app",
                "source_type": "clickhouse",
                "connection": {"database": "logs", "table_name": "app_b"},
                "is_connected": true
            },
            {
                "id": 20,
                "name": "svc-a",
                "source_type": "clickhouse",
                "connection": {"database": "logs", "table_name": "shared"},
                "is_connected": true
            },
            {
                "id": 21,
                "name": "svc-b",
                "source_type": "clickhouse",
                "connection": {"database": "logs", "table_name": "shared"},
                "is_connected": true
            }
        ])),
    );
    server.stub(
        "GET",
        "/api/v1/teams/1/sources/10/schema",
        Stub::data(json!([{"name": "first_app", "type": "String"}])),
    );
    server.stub(
        "GET",
        "/api/v1/teams/1/sources/20/schema",
        Stub::data(json!([{"name": "first_shared", "type": "String"}])),
    );

    // v1 keeps legacy first-match behavior on both miss and cached second call.
    let v1_home = signed_in("v1-ambiguous-cache", &server.url);
    for attempt in 1..=2 {
        let out = logchef(&v1_home, &["sources", "-t", "prod", "--output", "json"]);
        assert_success(&out);
        let sources: Value = serde_json::from_str(&stdout(&out)).unwrap();
        assert_eq!(sources[0]["id"], 10, "v1 team attempt {attempt}");

        let out = logchef(
            &v1_home,
            &["schema", "-t", "1", "-S", "app", "--output", "json"],
        );
        assert_success(&out);
        let cols: Value = serde_json::from_str(&stdout(&out)).unwrap();
        assert_eq!(cols[0]["name"], "first_app", "v1 source attempt {attempt}");

        let out = logchef(
            &v1_home,
            &["schema", "-t", "1", "-S", "logs.shared", "--output", "json"],
        );
        assert_success(&out);
        let cols: Value = serde_json::from_str(&stdout(&out)).unwrap();
        assert_eq!(
            cols[0]["name"], "first_shared",
            "v1 shared target_ref attempt {attempt}"
        );
    }

    // v2 fails with exit 6 and candidates on BOTH first call and cached second call,
    // and never tells the user to pass --id (which teams/sources lack).
    let v2_home = signed_in("v2-ambiguous-cache", &server.url);
    for attempt in 1..=2 {
        let out = logchef(
            &v2_home,
            &[
                "--output-version",
                "2",
                "sources",
                "-t",
                "prod",
                "--output",
                "json",
            ],
        );
        assert_eq!(exit_code(&out), 6, "v2 team attempt {attempt}");
        let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
        assert_eq!(err_json["error"]["error_type"], "ambiguous_identifier");
        assert_eq!(
            err_json["error"]["candidates"],
            json!([{"id": 1, "name": "Prod"}, {"id": 2, "name": "prod"}])
        );
        assert!(
            !err_json["error"]["message"]
                .as_str()
                .unwrap()
                .contains("--id"),
            "{err_json}"
        );
        assert_eq!(err_json["error"]["hint"], "pass the numeric ID instead");

        let out = logchef(
            &v2_home,
            &[
                "--output-version",
                "2",
                "schema",
                "-t",
                "1",
                "-S",
                "app",
                "--output",
                "json",
            ],
        );
        assert_eq!(exit_code(&out), 6, "v2 source attempt {attempt}");
        let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
        assert_eq!(
            err_json["error"]["candidates"],
            json!([{"id": 10, "name": "App"}, {"id": 11, "name": "app"}])
        );

        let out = logchef(
            &v2_home,
            &[
                "--output-version",
                "2",
                "schema",
                "-t",
                "1",
                "-S",
                "logs.shared",
                "--output",
                "json",
            ],
        );
        assert_eq!(exit_code(&out), 6, "v2 shared target_ref attempt {attempt}");
        let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
        assert_eq!(
            err_json["error"]["candidates"],
            json!([{"id": 20, "name": "svc-a"}, {"id": 21, "name": "svc-b"}])
        );
    }
}

#[test]
fn collections_all_digits_preserves_v1_name_first_and_v2_id_first() {
    let server = FakeServer::start(false);
    let make_collection = |id: i64, name: &str, query: &str| {
        json!({
            "id": id,
            "name": name,
            "created_from_team_id": 1,
            "source_id": 2,
            "query_language": "logchefql",
            "editor_mode": "visual",
            "query_content": json!({"version": 2, "content": query}).to_string()
        })
    };
    server.stub(
        "GET",
        "/api/v1/saved-queries",
        Stub::data(json!([
            make_collection(1, "404", "name=\"404\""),
            make_collection(404, "other", "id=\"404\""),
            make_collection(2, "Dup", "dup=\"first\""),
            make_collection(3, "dup", "dup=\"second\"")
        ])),
    );
    server.stub(
        "POST",
        "/api/v1/teams/1/sources/2/logchefql/query",
        Stub::data(json!({
            "logs": [{"msg": "ok"}],
            "columns": [{"name": "msg", "type": "String"}],
            "stats": {"execution_time_ms": 1, "rows_read": 1, "bytes_read": 10}
        })),
    );

    let home = signed_in("collections-404", &server.url);
    let last_query = || {
        server
            .requests_to("POST", "/api/v1/teams/1/sources/2/logchefql/query")
            .last()
            .unwrap()
            .json()["query"]
            .as_str()
            .unwrap()
            .to_owned()
    };

    // v1 default: name match wins for "404" (id 1), duplicate names pick first match (id 2).
    let out = logchef(
        &home,
        &[
            "collections",
            "404",
            "-t",
            "1",
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    assert_eq!(last_query(), "name=\"404\"");

    let out = logchef(
        &home,
        &[
            "collections",
            "dup",
            "-t",
            "1",
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    assert_eq!(last_query(), "dup=\"first\"");

    // v1 with explicit --id: forces numeric ID lookup (id 404).
    let out = logchef(
        &home,
        &[
            "collections",
            "404",
            "--id",
            "-t",
            "1",
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    assert_eq!(last_query(), "id=\"404\"");

    // v2 default: all-digits resolves as ID (id 404).
    let out = logchef(
        &home,
        &[
            "--output-version",
            "2",
            "collections",
            "404",
            "-t",
            "1",
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    assert_eq!(last_query(), "id=\"404\"");

    // v2 with --name: resolves collection named "404" (id 1).
    let out = logchef(
        &home,
        &[
            "--output-version",
            "2",
            "collections",
            "404",
            "--name",
            "-t",
            "1",
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    assert_eq!(last_query(), "name=\"404\"");

    // v2 with duplicate names: exits 6 with candidates.
    let out = logchef(
        &home,
        &[
            "--output-version",
            "2",
            "collections",
            "dup",
            "-t",
            "1",
            "-S",
            "2",
            "--output",
            "json",
        ],
    );
    assert_eq!(exit_code(&out), 6);
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(
        err_json["error"]["candidates"],
        json!([{"id": 2, "name": "Dup"}, {"id": 3, "name": "dup"}])
    );
}

#[test]
fn v2_streaming_mid_stream_drop_emits_error_on_own_line_and_exits_8() {
    let start_dropping_server = |partial_body: &'static str| {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let url = format!("http://127.0.0.1:{}", listener.local_addr().unwrap().port());
        std::thread::spawn(move || {
            for mut stream in listener.incoming().map_while(Result::ok) {
                std::thread::spawn(move || {
                    let mut reader = BufReader::new(stream.try_clone().unwrap());
                    let mut line = String::new();
                    if reader.read_line(&mut line).unwrap_or(0) == 0 {
                        return;
                    }
                    let path = line.split_whitespace().nth(1).unwrap_or("").to_string();
                    let mut content_len: usize = 0;
                    loop {
                        let mut h = String::new();
                        if reader.read_line(&mut h).unwrap_or(0) == 0 || h.trim().is_empty() {
                            break;
                        }
                        if let Some((k, v)) = h.split_once(':')
                            && k.trim().eq_ignore_ascii_case("content-length")
                        {
                            content_len = v.trim().parse().unwrap_or(0);
                        }
                    }
                    if content_len > 0 {
                        let mut sink = vec![0u8; content_len];
                        let _ = reader.read_exact(&mut sink);
                    }
                    if path.contains("/logs/export") {
                        // Promise 500 bytes, write only the partial body, then drop the socket.
                        let _ = write!(
                            stream,
                            "HTTP/1.1 200 OK\r\nContent-Type: application/x-ndjson\r\nContent-Length: 500\r\nConnection: close\r\n\r\n{partial_body}"
                        );
                        let _ = stream.flush();
                    } else {
                        let payload = json!({
                            "status": "success",
                            "data": {
                                "id": 2,
                                "name": "app-logs",
                                "source_type": "clickhouse",
                                "is_connected": true
                            }
                        })
                        .to_string();
                        let _ = write!(
                            stream,
                            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{payload}",
                            payload.len()
                        );
                    }
                });
            }
        });
        url
    };

    // Case 1: partial chunk does NOT end in a newline -> CLI writes `\n` before the JSON error.
    let url = start_dropping_server("{\"row\":1}\n{\"partial\":1");
    let home = signed_in("v2-stream-drop-midline", &url);
    let out = logchef(
        &home,
        &[
            "--output-version",
            "2",
            "sql",
            "SELECT 1",
            "-t",
            "1",
            "-S",
            "2",
            "--stream",
            "--output",
            "jsonl",
        ],
    );
    assert_eq!(exit_code(&out), 8, "stderr={}", stderr(&out));
    let out_text = stdout(&out);
    let lines: Vec<&str> = out_text.lines().collect();
    assert_eq!(lines.len(), 3, "stdout={out_text:?}");
    assert_eq!(lines[0], "{\"row\":1}");
    assert_eq!(lines[1], "{\"partial\":1");
    let err_json: Value = serde_json::from_str(lines[2])
        .unwrap_or_else(|e| panic!("error line is not valid JSON: {e}\nline={}", lines[2]));
    assert_eq!(err_json["error"]["error_type"], "network_error");
    assert_eq!(err_json["error"]["retryable"], true);

    // Case 2: partial chunk DOES end in a newline -> no blank line before the JSON error.
    let url = start_dropping_server("{\"row\":1}\n");
    let home = signed_in("v2-stream-drop-newline", &url);
    let out = logchef(
        &home,
        &[
            "--output-version",
            "2",
            "sql",
            "SELECT 1",
            "-t",
            "1",
            "-S",
            "2",
            "--stream",
            "--output",
            "jsonl",
        ],
    );
    assert_eq!(exit_code(&out), 8);
    let out_text = stdout(&out);
    let lines: Vec<&str> = out_text.lines().collect();
    assert_eq!(lines.len(), 2, "stdout={out_text:?}");
    assert_eq!(lines[0], "{\"row\":1}");
    let err_json: Value = serde_json::from_str(lines[1]).unwrap();
    assert_eq!(err_json["error"]["error_type"], "network_error");
    assert_eq!(err_json["error"]["retryable"], true);
}

#[test]
fn v2_audit_list_all_breaks_on_repeated_cursor() {
    let url = start_scripted_server(|_method, _path| {
        (
            200,
            json!({
                "status": "success",
                "data": {
                    "events": [sample_audit_event("evt-1", "source.update")],
                    "next_cursor": "stuck-cursor"
                }
            }),
        )
    });
    let home = signed_in("v2-audit-stuck-cursor", &url);
    let out = logchef(
        &home,
        &[
            "--output-version",
            "2",
            "audit",
            "list",
            "--all",
            "--output",
            "json",
        ],
    );
    assert_success(&out);
    let body: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(body["items"].as_array().unwrap().len(), 2);
    assert!(body["next_cursor"].is_null());
}

#[test]
fn tail_quiet_silences_reconnecting_lines() {
    use std::sync::atomic::{AtomicUsize, Ordering};

    let start_flaky_sse = || {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let url = format!("http://127.0.0.1:{}", listener.local_addr().unwrap().port());
        let calls = std::sync::Arc::new(AtomicUsize::new(0));
        std::thread::spawn(move || {
            for mut stream in listener.incoming().map_while(Result::ok) {
                let calls = std::sync::Arc::clone(&calls);
                std::thread::spawn(move || {
                    let mut reader = BufReader::new(stream.try_clone().unwrap());
                    let mut line = String::new();
                    if reader.read_line(&mut line).unwrap_or(0) == 0 {
                        return;
                    }
                    loop {
                        let mut h = String::new();
                        if reader.read_line(&mut h).unwrap_or(0) == 0 || h.trim().is_empty() {
                            break;
                        }
                    }
                    if calls.fetch_add(1, Ordering::SeqCst) == 0 {
                        let body = r#"{"status":"error","message":"temporarily down"}"#;
                        let _ = write!(
                            stream,
                            "HTTP/1.1 503 Service Unavailable\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                            body.len()
                        );
                    } else {
                        let sse = "event: rows\ndata: [{\"msg\":\"hello\"}]\n\n";
                        let _ = write!(
                            stream,
                            "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{sse}",
                            sse.len()
                        );
                    }
                });
            }
        });
        url
    };

    let url = start_flaky_sse();
    let home = signed_in("tail-noisy", &url);
    let out = logchef(
        &home,
        &[
            "tail",
            "level=\"error\"",
            "-t",
            "1",
            "-S",
            "2",
            "--max-lines",
            "1",
            "--output",
            "msg",
        ],
    );
    assert_success(&out);
    assert_eq!(stdout(&out).trim(), "hello");
    assert!(stderr(&out).contains("reconnecting"), "{}", stderr(&out));

    let url = start_flaky_sse();
    let home = signed_in("tail-quiet", &url);
    let out = logchef(
        &home,
        &[
            "--quiet",
            "tail",
            "level=\"error\"",
            "-t",
            "1",
            "-S",
            "2",
            "--max-lines",
            "1",
            "--output",
            "msg",
        ],
    );
    assert_success(&out);
    assert_eq!(stdout(&out).trim(), "hello");
    assert!(
        stderr(&out).is_empty(),
        "--quiet must silence tail reconnecting lines: {:?}",
        stderr(&out)
    );
}

#[test]
fn v2_ignores_pre_upgrade_unversioned_resolve_cache() {
    use std::time::{SystemTime, UNIX_EPOCH};

    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/me/teams",
        Stub::data(json!([
            {"id": 1, "name": "Prod"},
            {"id": 2, "name": "prod"}
        ])),
    );
    server.stub(
        "GET",
        "/api/v1/teams/1/sources",
        Stub::data(json!([
            {
                "id": 20,
                "name": "svc-a",
                "source_type": "clickhouse",
                "connection": {"database": "logs", "table_name": "shared"},
                "is_connected": true
            },
            {
                "id": 21,
                "name": "svc-b",
                "source_type": "clickhouse",
                "connection": {"database": "logs", "table_name": "shared"},
                "is_connected": true
            }
        ])),
    );
    // If a stale pre-upgrade cache entry were trusted, these endpoints would succeed (exit 0).
    server.stub("GET", "/api/v1/teams/99/sources", Stub::data(json!([])));
    server.stub(
        "GET",
        "/api/v1/teams/1/sources/20/schema",
        Stub::data(json!([{"name": "stale", "type": "String"}])),
    );

    let home = signed_in("v2-pre-upgrade-cache", &server.url);
    let safe_name = server.url.replace("://", "_").replace(['/', ':', '.'], "_");
    let cache_dir = home.root.join(".cache").join("logchef");
    std::fs::create_dir_all(&cache_dir).unwrap();
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap()
        .as_secs();
    let legacy_cache = json!({
        "teams": {
            "prod": {
                "id": 1,
                "sources": {
                    "logs.shared": 20
                }
            },
            "old-team": {
                "id": 99,
                "sources": {}
            }
        },
        "updated_at": now
    });
    std::fs::write(
        cache_dir.join(format!("resolve_{safe_name}.json")),
        legacy_cache.to_string(),
    )
    .unwrap();

    let v2 = &[("LOGCHEF_OUTPUT_VERSION", "2")];

    // Ambiguous team previously collapsed in 0.5.0 cache must hit the server and exit 6.
    let out = logchef_env(&home, v2, &["sources", "-t", "prod", "--output", "json"]);
    assert_eq!(exit_code(&out), 6, "stdout={}", stdout(&out));
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "ambiguous_identifier");
    assert_eq!(
        err_json["error"]["candidates"],
        json!([{"id": 1, "name": "Prod"}, {"id": 2, "name": "prod"}])
    );

    // Pre-rename team left behind in 0.5.0 cache must not resolve to stale ID 99.
    let out = logchef_env(
        &home,
        v2,
        &["sources", "-t", "old-team", "--output", "json"],
    );
    assert_eq!(exit_code(&out), 5, "stdout={}", stdout(&out));
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "not_found");
    assert!(
        server
            .requests_to("GET", "/api/v1/teams/99/sources")
            .is_empty(),
        "stale cached team ID 99 must not be queried"
    );

    // Ambiguous source alias previously collapsed in 0.5.0 cache must hit the server and exit 6.
    let out = logchef_env(
        &home,
        v2,
        &["schema", "-t", "1", "-S", "logs.shared", "--output", "json"],
    );
    assert_eq!(exit_code(&out), 6, "stdout={}", stdout(&out));
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "ambiguous_identifier");
    assert_eq!(
        err_json["error"]["candidates"],
        json!([{"id": 20, "name": "svc-a"}, {"id": 21, "name": "svc-b"}])
    );
    assert!(
        server
            .requests_to("GET", "/api/v1/teams/1/sources/20/schema")
            .is_empty(),
        "stale cached source ID 20 must not be queried"
    );
}

#[test]
fn v2_response_serde_json_decode_error_exits_1_while_v1_unchanged() {
    let server = FakeServer::start(false);
    // HTTP 200 resolved saved query whose `query_content` fails serde_json decoding in the CLI.
    server.stub(
        "GET",
        "/api/v1/saved-queries/1/resolve",
        Stub::data(json!({
            "id": 1,
            "name": "broken-query",
            "source_id": 2,
            "query_language": "logchefql",
            "editor_mode": "visual",
            "query_content": "{not valid json",
            "resolved_team_id": 1
        })),
    );
    // HTTP 200 schema advisor payload that fails serde_json::from_value into SchemaAdvice.
    server.stub(
        "GET",
        "/api/v1/admin/sources/1/advisor",
        Stub::data(json!({
            "source_id": "not-an-integer"
        })),
    );

    let home = signed_in("v2-response-decode", &server.url);
    let v2 = &[("LOGCHEF_OUTPUT_VERSION", "2")];

    // v2: malformed server payload decoded via serde_json exits 1 (unexpected_error), not 7.
    let out = logchef_env(&home, v2, &["saved-queries", "1", "--output", "json"]);
    assert_eq!(
        exit_code(&out),
        1,
        "stdout={} stderr={}",
        stdout(&out),
        stderr(&out)
    );
    let err_json: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(err_json["error"]["error_type"], "unexpected_error");
    assert_eq!(err_json["error"]["retryable"], false);
    assert!(
        err_json["error"]["message"]
            .as_str()
            .unwrap_or_default()
            .contains("Failed to parse query content"),
        "error={err_json}"
    );

    // v2: advisor response failing serde_json::from_value also exits 1, not 7.
    let out = logchef_env(&home, v2, &["advisor", "1"]);
    assert_eq!(
        exit_code(&out),
        1,
        "stdout={} stderr={}",
        stdout(&out),
        stderr(&out)
    );

    // v1: unchanged behavior (exit 1, empty stdout, stderr JSON error_type invalid_input).
    let out_v1 = logchef(&home, &["saved-queries", "1", "--output", "json"]);
    assert_eq!(exit_code(&out_v1), 1);
    assert!(stdout(&out_v1).is_empty(), "v1 stdout={}", stdout(&out_v1));
    let err_v1: Value = serde_json::from_str(stderr(&out_v1).trim()).unwrap();
    assert!(err_v1["error"]["status"].is_null());
    assert_eq!(err_v1["error"]["error_type"], "invalid_input");
}
