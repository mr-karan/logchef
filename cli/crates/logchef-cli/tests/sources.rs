#![cfg(target_os = "linux")]
mod common;
use common::*;
use serde_json::{Value, json};
const PATH: &str = "/api/v1/admin/sources";

#[test]
fn administer_sources_without_team() {
    let api = ApiTest::new("sources");
    api.request(
        "GET",
        PATH,
        &["sources", "list", "--all"],
        Value::Null,
        json!([]),
    );
    for name in ["stats", "activity"] {
        api.request(
            "GET",
            &format!("{PATH}/3/{name}"),
            &["sources", name, "3", "--admin"],
            Value::Null,
            json!({}),
        );
    }
    let path = &format!("{PATH}/3");
    let conn =
        json!({"base_url":"http://localhost","auth":{"mode":"bearer"},"headers":{"X-Key":""}});
    api.server
        .stub("GET", PATH, Stub::data(json!([{"id":3,"connection":conn}])));
    let data = json!({"id":3,"connection":conn});
    api.request(
        "PUT",
        path,
        &["sources", "update", "3", "--output-version", "2"],
        json!({"connection":conn}),
        data,
    );
    api.request(
        "PUT",
        path,
        &["sources", "update", "3"],
        json!({"description":"new"}),
        json!({}),
    );
    api.request(
        "DELETE",
        path,
        &["sources", "delete", "3", "--yes"],
        Value::Null,
        json!({}),
    );
}

#[test]
fn connection_secrets_are_input_only() {
    let api = ApiTest::new("source-secrets");
    let file = api.home.config_dir().join("input");
    for (cmd, path, conn, field) in [
        (
            "create",
            PATH,
            json!({"host":"localhost"}),
            "/connection/password",
        ),
        (
            "validate",
            "/api/v1/admin/sources/validate",
            json!({"auth":{"mode":"basic"}}),
            "/connection/auth/password",
        ),
        (
            "update",
            "/api/v1/admin/sources/3",
            json!({"auth":{"mode":"bearer"}}),
            "/connection/auth/token",
        ),
    ] {
        let method = if cmd == "update" { "PUT" } else { "POST" };
        api.server.stub(
            method,
            path,
            Stub::data(
                json!({"id":3,"connection":{"password":"sensitive","auth":{"token":"sensitive"}}}),
            ),
        );
        std::fs::write(&file, json!({"connection":conn}).to_string()).unwrap();
        let mut args = vec![
            "sources",
            cmd,
            "-f",
            file.to_str().unwrap(),
            "--secret-stdin",
        ];
        if cmd == "update" {
            args.push("3");
        }
        let out = api.invoke(&args, "sensitive\n");
        assert_success(&out);
        assert!(!stdout(&out).contains("sensitive") && !stderr(&out).contains("sensitive"));
        assert_eq!(
            api.server.requests_to(method, path)[0]
                .json()
                .pointer(field)
                .unwrap(),
            "sensitive"
        );
    }
    let bad = api.invoke(&["sources", "create", "--password", "sensitive"], "");
    assert_eq!(bad.status.code(), Some(2));
    assert!(!stderr(&bad).contains("sensitive"));
}

#[test]
fn inspection_preserves_provider_errors_and_redacts_connection_headers() {
    let api = ApiTest::new("inspect-errors");
    let path = "/api/v1/teams/2/sources/3";
    api.server.stub("GET",&format!("{path}/logs/stream-fields"),Stub::json(400,json!({"status":"error","error_type":"ValidationError","message":"Stream discovery unavailable"})));
    let out = api.invoke(
        &[
            "sources",
            "stream-fields",
            "3",
            "-t2",
            "--output-version",
            "2",
        ],
        "",
    );
    assert_eq!(out.status.code(), Some(7));
    assert!(stdout(&out).contains("Stream discovery unavailable"));
    let row = api.request(
        "GET",
        path,
        &["sources", "show", "3", "-t2"],
        Value::Null,
        json!({"connection":{"headers":{"X-Key":"private-value"}}}),
    );
    assert_eq!(row["connection"]["headers"]["X-Key"], "");
}

#[test]
fn validation_does_not_echo_an_unreadable_server_response() {
    let api = ApiTest::new("validate-private");
    api.server.stub(
        "POST",
        "/api/v1/admin/sources/validate",
        Stub::json(200, json!({"unexpected":"private-value"})),
    );
    let out = api.invoke(
        &["sources", "validate", "--output-version", "2"],
        r#"{"connection":{"password":"private-value"}}"#,
    );
    assert_eq!(out.status.code(), Some(1));
    assert!(!stdout(&out).contains("private-value") && !stderr(&out).contains("private-value"));
}
