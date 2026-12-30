#![cfg(target_os = "linux")]
mod common;
use common::*;
use serde_json::{Value, json};

#[test]
fn report_definition_actions_and_deletes() {
    let api = ApiTest::new("reports");
    let data = json!({"id":3,"name":"daily","recipients":[],"future":1});
    let path = "/api/v1/reports/3";
    for (method, path, args) in [
        ("GET", path, vec!["get", "3"]),
        (
            "GET",
            "/api/v1/reports/recipient-options",
            vec!["recipient-options"],
        ),
        (
            "POST",
            "/api/v1/reports/3/preview",
            vec!["preview-email", "3"],
        ),
        ("POST", "/api/v1/reports/3/pause", vec!["pause", "3"]),
        ("POST", "/api/v1/reports/3/resume", vec!["resume", "3"]),
        ("POST", "/api/v1/reports/3/claim", vec!["claim", "3"]),
    ] {
        let args = [&["reports"][..], &args].concat();
        assert_eq!(
            api.request(method, path, &args, Value::Null, data.clone()),
            data
        );
    }
    let body = json!({"name":"new","recipients":[]});
    api.request(
        "POST",
        "/api/v1/reports",
        &["reports", "create"],
        body.clone(),
        data.clone(),
    );
    let result = api.request(
        "PUT",
        path,
        &["reports", "update", "3", "--output-version", "2"],
        body,
        json!({"id":3,"name":"new","recipients":[]}),
    );
    assert_eq!(
        result["changes"]["name"],
        json!({"from":"daily","to":"new"})
    );
    for (cmd, path) in [
        ("delete", path),
        ("leave", "/api/v1/reports/3/recipients/me"),
    ] {
        api.server
            .stub("DELETE", path, Stub::json(204, Value::Null));
        assert_success(&api.invoke(&["reports", cmd, "3", "--yes"], ""));
        assert_eq!(api.server.requests_to("DELETE", path).len(), 1);
    }
}

#[test]
fn sends_only_to_self_by_default_and_preserves_the_accepted_run() {
    let api = ApiTest::new("run");
    let path = "/api/v1/reports/3/run";
    let data = json!({"id":9,"report_id":3,"status":"running","future":1});
    api.server.stub("POST", path, Stub::data(data.clone()));
    for (i, args) in [
        vec!["reports", "run", "3"],
        vec!["reports", "run", "3", "--all", "--output-version", "2"],
    ]
    .iter()
    .enumerate()
    {
        let out = api.invoke(args, "");
        assert_success(&out);
        assert_eq!(
            api.server.requests_to("POST", path)[i].json(),
            json!({"recipients":(["me","all"][i])})
        );
        let expected = if i == 0 {
            data.clone()
        } else {
            json!({"action":"sent","data":data,"dry_run":false})
        };
        assert_eq!(
            serde_json::from_str::<Value>(&stdout(&out)).unwrap(),
            expected
        );
    }
}
