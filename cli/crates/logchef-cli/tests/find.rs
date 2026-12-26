//! `logchef find` across several sources through the real binary against
//! the in-test server. Linux only: the tests place the config under
//! `$HOME/.config/logchef`.
#![cfg(target_os = "linux")]

mod common;

use common::*;
use serde_json::json;
use std::time::{Duration, Instant};

fn source(id: i64, name: &str) -> serde_json::Value {
    json!({"id": id, "name": name, "_meta_ts_field": "ts", "source_type": "clickhouse",
           "connection": {"database": "logs", "table_name": name}})
}

fn server_with_sources() -> FakeServer {
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/me/teams",
        Stub::data(json!([{"id": 1, "name": "platform"}])),
    );
    server.stub(
        "GET",
        "/api/v1/teams/1/sources",
        Stub::data(json!([source(1, "fast"), source(2, "slow")])),
    );
    let schema = Stub::data(json!([{"name": "service", "type": "String"}]));
    server.stub("GET", "/api/v1/teams/1/sources/1/schema", schema.clone());
    server.stub(
        "GET",
        "/api/v1/teams/1/sources/2/schema",
        schema.delay(Duration::from_secs(6)),
    );
    server.stub(
        "POST",
        "/api/v1/teams/1/sources/1/logs/query",
        Stub::data(json!({"logs": [{"matches": 42}], "columns": [], "stats": {}})),
    );
    server
}

#[test]
fn find_prints_the_matches_and_names_a_source_that_timed_out() {
    let server = server_with_sources();
    let home = TestHome::new("find-slow");
    home.write_config(&config_with(&server.url, json!({"token": PAT})));
    let started = Instant::now();
    let mut cmd = home.logchef();
    cmd.args([
        "find",
        "checkout-api",
        "-s",
        "24h",
        "--timeout",
        "1",
        "--no-samples",
    ]);
    let out = run(cmd);
    assert!(
        started.elapsed() < Duration::from_secs(5),
        "{:?}",
        started.elapsed()
    );
    assert_success(&out);
    assert_eq!(
        stdout(&out),
        "team=1 source=1 (logs.fast) matches=42 in 24h columns=service\n"
    );
    assert_eq!(
        stderr(&out),
        "Skipped 1 team or source (raise --timeout for slow sources):\n  \
         source 2 slow (team 1): timed out after 1s\n"
    );
    let count = &server.requests_to("POST", "/api/v1/teams/1/sources/1/logs/query")[0];
    assert!(
        count.json()["query_text"]
            .as_str()
            .unwrap()
            .contains("'checkout-api'"),
        "{}",
        count.body
    );
}

/// The query text of the count that `find --since <since>` sends to source 1.
fn count_query(server: &FakeServer, since: &str) -> String {
    let home = TestHome::new("find-since");
    home.write_config(&config_with(&server.url, json!({"token": PAT})));
    let mut cmd = home.logchef();
    cmd.args(["find", "x", "-S", "1", "--no-samples", "--since", since]);
    let out = run(cmd);
    assert_success(&out);
    let counts = server.requests_to("POST", "/api/v1/teams/1/sources/1/logs/query");
    let query = counts.last().unwrap().json()["query_text"].clone();
    query.as_str().unwrap().to_string()
}

#[test]
fn find_searches_the_window_that_since_names() {
    let clickhouse = server_with_sources();
    let victorialogs = server_with_sources();
    victorialogs.stub(
        "GET",
        "/api/v1/teams/1/sources",
        Stub::data(
            json!([{"id": 1, "name": "vl", "source_type": "victorialogs",
            "connection": {"base_url": "http://vl:9428"}}]),
        ),
    );
    for (since, interval, time) in [
        ("30s", "INTERVAL 30 SECOND", "_time:30s "),
        ("15m", "INTERVAL 15 MINUTE", "_time:15m "),
        ("45", "INTERVAL 45 MINUTE", "_time:45m "),
        ("6h", "INTERVAL 6 HOUR", "_time:6h "),
        ("7d", "INTERVAL 7 DAY", "_time:7d "),
        ("2w", "INTERVAL 2 WEEK", "_time:2w "),
        ("1y", "INTERVAL 1 YEAR", "_time:1y "),
    ] {
        let sql = count_query(&clickhouse, since);
        assert!(sql.ends_with(interval), "{since}: {sql}");
        let logsql = count_query(&victorialogs, since);
        assert!(logsql.starts_with(time), "{since}: {logsql}");
    }
}

#[test]
fn find_rejects_a_since_it_cannot_convert() {
    let server = server_with_sources();
    let home = TestHome::new("find-bad-since");
    home.write_config(&config_with(&server.url, json!({"token": PAT})));
    for since in [
        "yesterday",
        "1h30m",
        "500ms",
        "-5m",
        "1é",
        "m",
        "99999999999d",
        "",
    ] {
        let mut cmd = home.logchef();
        cmd.args(["find", "x", &format!("--since={since}")]);
        let out = run(cmd);
        assert!(!out.status.success(), "{since:?} was accepted");
        let err = stderr(&out);
        assert!(err.contains(&format!("'{since}'")), "{since:?}: {err}");
    }
    assert!(server.state().requests.is_empty());
}

#[test]
fn find_fails_when_no_source_could_be_searched() {
    let server = server_with_sources();
    let home = TestHome::new("find-all-slow");
    home.write_config(&config_with(&server.url, json!({"token": PAT})));
    let mut cmd = home.logchef();
    cmd.args([
        "find",
        "x",
        "-S",
        "slow",
        "--timeout",
        "1",
        "--output",
        "json",
    ]);
    let out = run(cmd);
    assert!(!out.status.success());
    assert_eq!(stdout(&out), "[]\n");
    let err = stderr(&out);
    assert!(
        err.contains("source 2 slow (team 1): timed out after 1s"),
        "{err}"
    );
    assert!(err.contains("No source could be searched"), "{err}");
}
