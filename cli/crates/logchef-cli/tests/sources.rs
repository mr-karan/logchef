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
