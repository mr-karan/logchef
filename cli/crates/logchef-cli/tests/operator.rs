#![cfg(target_os = "linux")]
mod common;
use common::*;
use serde_json::{Value, json};

#[test]
fn advisor_and_provisioning() {
    let api = ApiTest::new("advisor");
    let path = "/api/v1/admin/sources/3/advisor/findings/f-1/dismissal";
    api.server.stub("PUT", path, Stub::data(json!({})));
    assert_success(&api.invoke(&["advisor", "dismiss", "3", "f-1", "--reason", "known"], ""));
    assert_eq!(
        api.server.requests_to("PUT", path)[0].json(),
        json!({"reason":"known"})
    );
    api.server
        .stub("DELETE", path, Stub::json(204, Value::Null));
    assert_success(&api.invoke(&["advisor", "restore", "3", "f-1", "--yes"], ""));
    assert_eq!(api.server.requests_to("DELETE", path).len(), 1);
    let path = "/api/v1/admin/sources/3/advisor/schedule";
    api.server
        .stub("PUT", path, Stub::data(json!({"enabled":false})));
    assert_success(&api.invoke(&["advisor", "schedule", "3", "--enabled", "false"], ""));
    assert_eq!(
        api.server.requests_to("PUT", path)[0].json(),
        json!({"enabled":false})
    );
    api.request(
        "GET",
        "/api/v1/admin/provisioning/export",
        &["provisioning", "export"],
        Value::Null,
        json!({}),
    );
}
