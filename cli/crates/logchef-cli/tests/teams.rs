#![cfg(target_os = "linux")]
mod common;
use common::*;
use serde_json::{Value, json};

#[test]
fn team_lifecycle_and_access() {
    let api = ApiTest::new("teams");
    let team = json!({"id":2,"name":"support"});
    let admin = "/api/v1/admin/teams";
    let path = "/api/v1/teams/2";
    let members = "/api/v1/teams/2/members";
    let links = "/api/v1/teams/2/sources";
    api.request(
        "GET",
        admin,
        &["teams", "list", "--all"],
        Value::Null,
        json!([team]),
    );
    api.request(
        "GET",
        "/api/v1/admin/team-memberships",
        &["teams", "memberships"],
        Value::Null,
        json!([]),
    );
    api.request(
        "POST",
        admin,
        &["teams", "create"],
        json!({"name":"support"}),
        team.clone(),
    );
    api.request(
        "GET",
        path,
        &["teams", "get", "2"],
        Value::Null,
        team.clone(),
    );
    api.request(
        "PUT",
        path,
        &["teams", "update", "2"],
        json!({"description":"new"}),
        team,
    );
    api.request(
        "GET",
        members,
        &["teams", "members", "list", "2"],
        Value::Null,
        json!([{"user_id":7,"role":"member"}]),
    );
    api.request(
        "POST",
        members,
        &["teams", "members", "add", "2"],
        json!({"user_id":7,"role":"member"}),
        json!({}),
    );
    let data = api.request(
        "PUT",
        &format!("{members}/7"),
        &[
            "teams",
            "members",
            "update",
            "2",
            "7",
            "--output-version",
            "2",
        ],
        json!({"role":"editor"}),
        json!({"message":"ok"}),
    );
    assert_eq!(
        data["changes"]["role"],
        json!({"from":"member","to":"editor"})
    );
    api.request(
        "DELETE",
        &format!("{members}/7"),
        &["teams", "members", "remove", "2", "7", "--yes"],
        Value::Null,
        json!({}),
    );
    api.server.stub("POST", links, Stub::data(json!({})));
    assert_success(&api.invoke(&["teams", "sources", "link", "2", "3"], ""));
    assert_eq!(
        api.server.requests_to("POST", links)[0].json(),
        json!({"source_id":3})
    );
    api.request(
        "DELETE",
        &format!("{links}/3"),
        &["teams", "sources", "unlink", "2", "3", "--yes"],
        Value::Null,
        json!({}),
    );
    api.request(
        "DELETE",
        &format!("{admin}/2"),
        &["teams", "delete", "2", "--yes"],
        Value::Null,
        json!({}),
    );
}
#[test]
fn managed_team_and_service_account_rejections_preserve_policy_codes() {
    let api = ApiTest::new("team-policy");
    for (method, path, args, kind, code) in [
        (
            "DELETE",
            "/api/v1/admin/teams/2",
            vec!["teams", "delete", "2", "--yes"],
            "ManagedResourceError",
            4,
        ),
        (
            "POST",
            "/api/v1/teams/2/members",
            vec!["teams", "members", "add", "2"],
            "session_required",
            3,
        ),
    ] {
        api.server.stub(
            method,
            path,
            Stub::json(
                403,
                json!({"status":"error","message":"Forbidden","error_type":kind}),
            ),
        );
        let out = api.invoke(
            &[&args[..], &["--output-version", "2"]].concat(),
            r#"{"user_id":7,"role":"member"}"#,
        );
        assert_eq!(out.status.code(), Some(code), "{}", stdout(&out));
        assert_eq!(
            serde_json::from_str::<Value>(&stdout(&out)).unwrap()["error"]["error_type"],
            kind
        );
    }
}
