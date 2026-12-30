#![cfg(target_os = "linux")]
mod common;
use common::*;
use serde_json::{Value, json};

#[test]
fn inspect_accounts_settings_and_shared_content() {
    let api = ApiTest::new("admin");
    for (command, path) in [
        ("users list", "users"),
        ("users list --admin", "admin/users"),
        ("users get 7", "admin/users/7"),
        ("tokens list", "me/tokens"),
        ("service-accounts list", "admin/service-accounts"),
        (
            "service-accounts tokens 8",
            "admin/service-accounts/8/tokens",
        ),
        ("service-accounts teams 8", "admin/service-accounts/8/teams"),
        ("settings list", "admin/settings"),
        (
            "settings list --category alerts",
            "admin/settings/category/alerts",
        ),
        (
            "settings get alerts.smtp_port",
            "admin/settings/alerts.smtp_port",
        ),
        ("activity", "admin/query-stats"),
        ("saved-queries --all", "admin/saved-queries"),
        ("collections links-report", "admin/collection-links/report"),
    ] {
        let args: Vec<_> = command.split_whitespace().collect();
        let data = json!([{"future":true}]);
        assert_eq!(
            api.request(
                "GET",
                &format!("/api/v1/{path}"),
                &args,
                Value::Null,
                data.clone()
            ),
            data
        );
    }
}

#[test]
fn activity_filters_and_ambiguous_names() {
    let api = ApiTest::new("admin-filter");
    let path = "/api/v1/admin/query-stats";
    api.server.stub("GET", path, Stub::data(json!({})));
    assert_success(&api.invoke(
        &[
            "activity",
            "--days",
            "7",
            "--account",
            "all",
            "--source-id",
            "3",
            "--user-id",
            "2",
        ],
        "",
    ));
    assert_eq!(
        api.server.requests_to("GET", path)[0].path,
        "/api/v1/admin/query-stats?days=7&account=all&source_id=3&user_id=2"
    );
    api.server.stub(
        "GET",
        "/api/v1/admin/users",
        Stub::data(json!([
            {"id":1,"email":"one@example.com","role":"admin","full_name":"Sam"},
            {"id":2,"email":"two@example.com","role":"member","full_name":"Sam"}
        ])),
    );
    let out = api.invoke(&["users", "get", "Sam", "--output-version", "2"], "");
    assert_eq!(out.status.code(), Some(6));
    assert_eq!(
        serde_json::from_str::<Value>(&stdout(&out)).unwrap()["error"]["candidates"][1]["id"],
        2
    );
}
