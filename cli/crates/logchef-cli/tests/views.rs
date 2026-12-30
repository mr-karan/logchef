#![cfg(target_os = "linux")]

mod common;
use common::*;
use serde_json::{Value, json};

#[test]
fn views_use_the_team_and_source_and_send_the_loaded_revision() {
    let api = ApiTest::new("view-crud");
    let list = "/api/v1/teams/2/sources/3/views";
    let path = &format!("{list}/7");
    let body = json!({"name":"Table","scope":"personal","definition":{"version":1,"display_mode":"table"}});
    let view = json!({"name":"Table","scope":"personal","definition":body["definition"],"id":7,"revision":2,"extra":123});
    assert_eq!(
        api.request(
            "POST",
            list,
            &["views", "create", "-t2", "-S3"],
            body,
            view.clone()
        ),
        view
    );
    assert_eq!(
        api.request(
            "GET",
            path,
            &["views", "get", "7", "-t2", "-S3"],
            Value::Null,
            view.clone()
        ),
        view
    );
    let mut update = json!({"name":"Table","definition":view["definition"]});
    api.server.stub("PUT", path, Stub::data(view.clone()));
    let out = api.invoke(
        &["views", "update", "7", "-t2", "-S3", "--if-revision", "1"],
        &update.to_string(),
    );
    assert_success(&out);
    update["revision"] = json!(1);
    let request = &api.server.requests_to("PUT", path)[0];
    assert_eq!(request.json(), update);
    assert_eq!(&request.path, path);
    for (method, command) in [("PUT", "set-default"), ("DELETE", "clear-default")] {
        assert_eq!(
            api.request(
                method,
                &format!("{path}/default"),
                &["views", command, "7", "-t2", "-S3"],
                Value::Null,
                view.clone()
            ),
            view
        );
    }
    api.server.stub(
        "PUT",
        path,
        Stub::json(
            409,
            json!({"status":"error","error_type":"ConflictError","message":"stale"}),
        ),
    );
    let out = api.invoke(
        &[
            "views",
            "update",
            "7",
            "-t2",
            "-S3",
            "--output-version",
            "2",
        ],
        &update.to_string(),
    );
    assert_eq!(out.status.code(), Some(6), "{}", stdout(&out));
    assert_eq!(
        serde_json::from_str::<Value>(&stdout(&out)).unwrap()["error"]["status"],
        409
    );
    let deleted = json!({"message":"View deleted"});
    assert_eq!(
        api.request(
            "DELETE",
            path,
            &["views", "delete", "7", "-t2", "-S3", "--yes"],
            Value::Null,
            deleted.clone()
        ),
        deleted
    );
}
