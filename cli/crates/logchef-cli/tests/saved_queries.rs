#![cfg(target_os = "linux")]

mod common;

use common::*;
use serde_json::{Value, json};

#[test]
fn saved_query_crud_preserves_raw_data_and_partial_updates() {
    let api = ApiTest::new("query-crud");
    let body = json!({"name":"Errors","source_id":3,"query_language":"logchefql","editor_mode":"builder","query_content":r#"{"version":2,"content":"level=error","limit":10}"#});
    let mut saved = body.clone();
    saved["id"] = json!(7);
    saved["future_field"] = json!(true);
    let path = "/api/v1/saved-queries/7";
    assert_eq!(
        api.request(
            "POST",
            "/api/v1/saved-queries",
            &["saved-queries", "create"],
            body,
            saved.clone()
        ),
        saved
    );
    api.server
        .stub("GET", "/api/v1/saved-queries", Stub::data(json!([saved])));
    assert_eq!(
        api.request(
            "GET",
            path,
            &["saved-queries", "get", "Errors"],
            Value::Null,
            saved.clone()
        ),
        saved
    );
    saved["name"] = json!("Errors2");
    assert_eq!(
        api.request(
            "PUT",
            path,
            &["saved-queries", "update", "7", "--output-version", "2"],
            json!({"name":"Errors2"}),
            saved.clone()
        ),
        json!({"action":"updated","dry_run":false,"data":saved,"changes":{"name":{"from":"Errors","to":"Errors2"}}})
    );
    let refused = api.invoke(&["saved-queries", "delete", "7"], "");
    assert!(!refused.status.success());
    assert!(api.server.requests_to("DELETE", path).is_empty());
    let deleted = json!({"message":"Saved query deleted successfully"});
    assert_eq!(
        api.request(
            "DELETE",
            path,
            &["saved-queries", "delete", "7", "--yes"],
            Value::Null,
            deleted.clone()
        ),
        deleted
    );
}

#[test]
fn saved_query_write_requires_a_token_and_rejects_unknown_fields() {
    let api = ApiTest::new("query-write");
    let out = api.invoke(
        &["saved-queries", "update", "7", "--output-version", "2"],
        r#"{"source_id":9}"#,
    );
    assert_eq!(out.status.code(), Some(7));
    api.home.write_config(&config_with(
        &api.server.url,
        json!({"oauth":api.server.issue_grant(false)}),
    ));
    let out = api.invoke(&["saved-queries", "create", "--output-version", "2"], "{}");
    assert_eq!(out.status.code(), Some(4));
    assert!(
        stdout(&out).contains("API token with saved_queries:write"),
        "{}",
        stdout(&out)
    );
    assert!(api.server.state().requests.is_empty());
}
