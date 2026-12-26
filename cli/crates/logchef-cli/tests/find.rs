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

const COLUMNS: [&str; 6] = ["service", "service_name", "job_name", "app", "host", "msg"];

/// Source 1 `shared` of `kind` in teams 1 to 3, with the six default columns.
/// Only `service` matches, 42 times.
fn server_with_shared_source(kind: &str) -> FakeServer {
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/me/teams",
        Stub::data(json!([{"id": 1, "name": "a"}, {"id": 2, "name": "b"}, {"id": 3, "name": "c"}])),
    );
    let mut shared = source(1, "shared");
    shared["source_type"] = json!(kind);
    let columns: Vec<_> = COLUMNS
        .iter()
        .map(|name| json!({"name": name, "type": "String"}))
        .collect();
    // One row answers the count and every sample query, as each reads only
    // its own fields.
    let row = json!({"matches": 42, "service": "checkout-api", "c": 42,
        "__lc_m0": 42, "__lc_m1": 0, "__lc_m2": 0, "__lc_m3": 0, "__lc_m4": 0, "__lc_m5": 0});
    for team in 1..=3 {
        let base = format!("/api/v1/teams/{team}/sources");
        server.stub("GET", &base, Stub::data(json!([shared.clone()])));
        server.stub(
            "GET",
            &format!("{base}/1/schema"),
            Stub::data(json!(columns)),
        );
        server.stub(
            "POST",
            &format!("{base}/1/logs/query"),
            Stub::data(json!({"logs": [row.clone()], "columns": [], "stats": {}})),
        );
    }
    server
}

fn find(server: &FakeServer, args: &[&str]) -> std::process::Output {
    let home = TestHome::new("find-shared");
    home.write_config(&config_with(&server.url, json!({"token": PAT})));
    let mut cmd = home.logchef();
    cmd.args(["find", "checkout"]).args(args);
    run(cmd)
}

/// The schema reads and log queries sent through teams 1 to 3.
fn requests_per_team(server: &FakeServer) -> [(usize, usize); 3] {
    [1, 2, 3].map(|team| {
        let base = format!("/api/v1/teams/{team}/sources/1");
        (
            server.requests_to("GET", &format!("{base}/schema")).len(),
            server
                .requests_to("POST", &format!("{base}/logs/query"))
                .len(),
        )
    })
}

#[test]
fn find_searches_a_source_shared_by_three_teams_once() {
    let server = server_with_shared_source("clickhouse");
    let out = find(&server, &["--no-samples", "--limit", "2"]);
    assert_success(&out);
    let row = |team| {
        format!(
            "team={team} source=1 (logs.shared) matches=42 in 24h columns={}\n",
            COLUMNS.join(",")
        )
    };
    assert_eq!(stdout(&out), row(1) + &row(2));
    assert_eq!(stderr(&out), "");
    let requests = requests_per_team(&server);
    let schemas: usize = requests.iter().map(|r| r.0).sum();
    let queries: usize = requests.iter().map(|r| r.1).sum();
    assert_eq!((schemas, queries), (1, 1), "{requests:?}");
}

#[test]
fn find_tries_the_next_team_when_one_is_denied() {
    let server = server_with_shared_source("clickhouse");
    // Teams are listed at once, so make team 1 the first to answer.
    for team in 2..=3 {
        let path = format!("/api/v1/teams/{team}/sources");
        let stub = server.state().stubs[&("GET".to_string(), path.clone())].clone();
        server.stub("GET", &path, stub.delay(Duration::from_millis(300)));
    }
    server.stub(
        "GET",
        "/api/v1/teams/1/sources/1/schema",
        Stub::json(403, json!({"status": "error", "message": "no access"})),
    );
    let out = find(&server, &["--no-samples", "--output", "json"]);
    assert_success(&out);
    let rows: serde_json::Value = serde_json::from_str(&stdout(&out)).unwrap();
    let teams: Vec<_> = rows
        .as_array()
        .unwrap()
        .iter()
        .map(|row| (row["team_id"].clone(), row["team_name"].clone()))
        .collect();
    assert_eq!(teams, [(json!(2), json!("b")), (json!(3), json!("c"))]);
    let err = stderr(&out);
    assert!(err.contains("source 1 shared (team 1): "), "{err}");
    assert!(err.contains("no access"), "{err}");
}

#[test]
fn find_samples_only_the_columns_that_matched() {
    for kind in ["clickhouse", "victorialogs"] {
        let server = server_with_shared_source(kind);
        let out = find(&server, &["-t", "1", "--output", "json"]);
        assert_success(&out);
        let rows: serde_json::Value = serde_json::from_str(&stdout(&out)).unwrap();
        assert_eq!(rows[0]["matches"], 42);
        assert_eq!(rows[0]["columns"], json!(COLUMNS));
        assert_eq!(
            rows[0]["samples"],
            json!([{"column": "service", "values": [{"value": "checkout-api", "count": 42}]}])
        );
        assert_eq!(requests_per_team(&server)[0], (1, 2), "{kind}");
    }
}

#[test]
fn find_names_what_the_query_limit_dropped() {
    let limited = Stub::json(
        429,
        json!({"status": "error", "message": "Too many active queries. Limit is 3."}),
    );
    for kind in ["clickhouse", "victorialogs"] {
        let server = server_with_shared_source(kind);
        let path = "/api/v1/teams/1/sources/1/logs/query";
        // The count succeeds, then the limit is reached for the sample.
        server.stub(
            "POST",
            path,
            Stub::data(json!({"logs": [{"matches": 42, "__lc_m0": 42, "__lc_m1": 0,
                "__lc_m2": 0, "__lc_m3": 0, "__lc_m4": 0, "__lc_m5": 0}],
                "columns": [], "stats": {}}))
            .delay(Duration::from_millis(500)),
        );
        let out = std::thread::scope(|scope| {
            let run = scope.spawn(|| find(&server, &["-t", "1", "--output", "json"]));
            let deadline = Instant::now() + Duration::from_secs(20);
            while server.requests_to("POST", path).is_empty() && Instant::now() < deadline {
                std::thread::sleep(Duration::from_millis(5));
            }
            std::thread::sleep(Duration::from_millis(100));
            server.stub("POST", path, limited.clone());
            run.join().unwrap()
        });
        assert_success(&out);
        assert_eq!(
            stderr(&out),
            "Samples missing for source 1 shared (team 1):\n  \
             service: API error: Too many active queries. Limit is 3.\n",
            "{kind}"
        );
    }

    let server = server_with_shared_source("clickhouse");
    server.stub("POST", "/api/v1/teams/1/sources/1/logs/query", limited);
    let err = stderr(&find(&server, &["-t", "1"]));
    assert!(err.contains("Skipped 1 team or source:\n"), "{err}");
    assert!(err.contains("Limit is 3."), "{err}");
}
