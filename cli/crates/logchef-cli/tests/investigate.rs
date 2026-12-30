#![cfg(target_os = "linux")]
mod common;
use common::*;
use serde_json::{Value, json};

#[test]
fn inspect_source_and_server() {
    let api = ApiTest::new("inspect");
    let data = json!({"future":true});
    assert_eq!(
        api.request("GET", "/api/v1/meta", &["meta"], Value::Null, data.clone()),
        data
    );
    for (cmd, suffix) in [
        ("show", ""),
        ("stats", "/stats"),
        ("activity", "/activity"),
        ("stream-fields", "/logs/stream-fields"),
    ] {
        assert_eq!(
            api.request(
                "GET",
                &format!("/api/v1/teams/2/sources/3{suffix}"),
                &["sources", cmd, "3", "-t2"],
                Value::Null,
                data.clone()
            ),
            data
        );
    }
}

#[test]
fn context_cancel_and_all_fields() {
    let api = ApiTest::new("context");
    let time = "2026-01-01T11:12:13.123456Z";
    let path = "/api/v1/teams/2/sources/3/logs/context";
    api.server.stub("POST", path, Stub::data(json!({})));
    assert_success(&api.invoke(
        &[
            "context",
            time,
            "-t2",
            "-S3",
            "--stream-labels",
            r#"{"app":"api"}"#,
        ],
        "",
    ));
    assert_eq!(
        api.server.requests_to("POST", path)[0].json(),
        json!({"timestamp_rfc3339":time,"stream_labels":{"app":"api"},"before_limit":10,"after_limit":10,"before_offset":0,"after_offset":0,"exclude_boundary":false})
    );
    assert_eq!(
        api.request(
            "POST",
            "/api/v1/teams/2/sources/3/logs/query/abc/cancel",
            &["cancel", "abc", "-t2", "-S3", "--output-version", "2"],
            Value::Null,
            json!({"query_id":"abc"})
        )["action"],
        "updated"
    );
    let path = "/api/v1/teams/2/sources/3/fields/values";
    api.server.stub("GET", path, Stub::data(json!([])));
    assert_success(&api.invoke(
        &[
            "fields", "--all", "-t2", "-S3", "--limit", "7", "--query", "a=b",
        ],
        "",
    ));
    let url = &api.server.requests_to("GET", path)[0].path;
    assert!(
        url.contains("?start_time=")
            && url.contains("&end_time=")
            && url.ends_with("&timezone=UTC&limit=7&logchefql=a%3Db"),
        "{url}"
    );
}
