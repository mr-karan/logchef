#![cfg(target_os = "linux")]

mod common;
use common::*;
use serde_json::{Value, json};

#[test]
fn shares_create_under_a_source_and_get_and_delete_by_token() {
    let api = ApiTest::new("query-shares");
    let body = json!({"payload":{"version":1,"mode":"logchefql","query":"level=error","limit":50,"layout":{"version":1,"display_mode":"table"}},"expires_in_seconds":300});
    let token = "-example_tok";
    let data =
        json!({"token":token,"source_id":3,"team_id":2,"payload":body["payload"],"future":true});
    let path = "/api/v1/query-shares/-example_tok";
    assert_eq!(
        api.request(
            "POST",
            "/api/v1/teams/2/sources/3/query-shares",
            &["shares", "create", "-t2", "-S3", "--output-version", "2"],
            body,
            data.clone()
        ),
        json!({"action":"created","dry_run":false,"data":data})
    );
    assert_eq!(
        api.request(
            "GET",
            path,
            &["shares", "get", token],
            Value::Null,
            data.clone()
        ),
        data
    );
    api.server
        .stub("DELETE", path, Stub::json(204, Value::Null));
    let out = api.invoke(
        &["shares", "delete", token, "--yes", "--output-version", "2"],
        "",
    );
    assert_success(&out);
    assert_eq!(api.server.requests_to("DELETE", path)[0].path, path);
    assert_eq!(
        serde_json::from_str::<Value>(&stdout(&out)).unwrap(),
        json!({"action":"deleted","dry_run":false,"data":null})
    );
}

#[test]
fn share_tokens_are_one_path_component() {
    let api = ApiTest::new("share-path");
    let out = api.invoke(&["shares", "get", "bad/token", "--output-version", "2"], "");
    assert_eq!(out.status.code(), Some(7));
    assert!(api.server.state().requests.is_empty());
}

#[test]
fn writes_explain_the_required_api_token_before_sending_a_request() {
    let api = ApiTest::new("document-auth");
    for (auth, expected) in [
        (json!({}), 3),
        (json!({"oauth":api.server.issue_grant(false)}), 4),
    ] {
        api.home.write_config(&config_with(&api.server.url, auth));
        for (family, scope) in [
            ("shares", "query_shares:write"),
            ("dashboards", "dashboards:write"),
            ("views", "saved_views:write"),
            ("collections", "collections:write"),
            ("saved-queries", "saved_queries:write"),
        ] {
            let out = api.invoke(&[family, "create", "--output-version", "2"], "{}");
            assert_eq!(
                out.status.code(),
                Some(expected),
                "{family}: {}",
                stdout(&out)
            );
            let error = serde_json::from_str::<Value>(&stdout(&out)).unwrap();
            let message = error["error"]["message"].as_str().unwrap();
            assert!(
                message.contains(scope)
                    && message.contains("API token")
                    && message.contains("OAuth"),
                "{message}"
            );
        }
    }
    assert!(api.server.state().requests.is_empty());
}
