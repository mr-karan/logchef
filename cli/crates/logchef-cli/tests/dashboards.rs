//! `logchef dashboards list` through the real binary against the in-test
//! server. Linux only: the tests place the config under
//! `$HOME/.config/logchef`.
#![cfg(target_os = "linux")]

mod common;

use common::*;
use serde_json::{Value, json};

#[test]
fn dashboards_list_asks_for_schema_2_and_prints_the_summaries() {
    let overview = json!({"id": 7, "name": "checkout-api overview", "description": "",
        "panel_count": 6, "panel_types": ["chart", "stat", "table", "toplist"], "tab_count": 2,
        "revision": 1, "can_edit": true, "can_delete": true, "corrupt": false, "report_count": 0,
        "created_at": "2026-11-20T10:00:00Z", "updated_at": "2026-11-21T09:30:00Z"});
    let broken = json!({"id": 9, "name": "old", "description": "", "panel_count": 0,
        "panel_types": [], "tab_count": 0, "revision": 4, "can_edit": false, "can_delete": false,
        "corrupt": true, "report_count": 0,
        "created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-02T00:00:00Z"});
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/dashboards",
        Stub::data(json!([overview, broken])),
    );
    let home = TestHome::new("dashboards-list");
    home.write_config(&config_with(&server.url, json!({"token": PAT})));

    let mut cmd = home.logchef();
    cmd.args(["dashboards", "list"]);
    let out = run(cmd);
    assert_success(&out);
    let rows: Vec<Vec<String>> = stdout(&out)
        .lines()
        .skip(2)
        .map(|l| l.split_whitespace().map(String::from).collect())
        .collect();
    assert_eq!(rows.len(), 2, "{}", stdout(&out));
    assert_eq!(
        rows[0],
        [
            "7",
            "checkout-api",
            "overview",
            "6",
            "2",
            "chart,stat,table,toplist",
            "yes",
            "2026-11-21",
            "09:30"
        ]
    );
    assert_eq!(
        rows[1],
        ["9", "old", "0", "0", "corrupt", "no", "2026-11-02", "00:00"]
    );
    let sent = server.requests_to("GET", "/api/v1/dashboards");
    assert_eq!(
        sent[0]
            .headers
            .get("x-logchef-dashboard-schema")
            .map(String::as_str),
        Some("2"),
        "without the schema header the server answers as to a schema 1 client"
    );

    let mut cmd = home.logchef();
    cmd.args(["dashboards", "list", "--output", "json"]);
    let out = run(cmd);
    let printed: Value = serde_json::from_str(&stdout(&out)).unwrap();
    assert_eq!(printed, json!([overview, broken]));
}

#[test]
fn export_round_trips_every_panel_field_and_checks_revision() {
    let api = ApiTest::new("dashboard-crud");
    let path = "/api/v1/dashboards/7";
    let panels = json!({"version":2,"features":["tabs","formats"],"tabs":[{"id":"one"},{"id":"two"}],
        "panels":[{"id":"p","viz":{"type":"stat","future":{"nested":[1,2,3]}}}]});
    let body = json!({"name":"Traffic","description":"example","panels":panels});
    let dashboard = json!({"id":7,"name":"Traffic","description":"example","panels":panels,"revision":3,"can_edit":true,"created_by":12,"corrupt":false});
    assert_eq!(
        api.request(
            "POST",
            "/api/v1/dashboards",
            &["dashboards", "create"],
            body.clone(),
            dashboard.clone()
        ),
        dashboard
    );
    assert_eq!(
        api.request(
            "GET",
            path,
            &["dashboards", "get", "7"],
            Value::Null,
            dashboard.clone()
        ),
        dashboard
    );
    let exported = api.request(
        "GET",
        path,
        &["dashboards", "export", "7"],
        Value::Null,
        dashboard.clone(),
    );
    let mut editable = body;
    editable["revision"] = json!(3);
    assert_eq!(exported, editable);
    assert_eq!(
        api.request(
            "PUT",
            path,
            &["dashboards", "update", "7", "-f", "-"],
            exported,
            dashboard.clone()
        ),
        dashboard
    );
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
            "dashboards",
            "update",
            "7",
            "--if-revision",
            "2",
            "--output-version",
            "2",
        ],
        &editable.to_string(),
    );
    assert_eq!(out.status.code(), Some(6), "{}", stdout(&out));
    assert_eq!(api.server.requests_to("PUT", path)[1].json()["revision"], 2);
    assert_eq!(
        serde_json::from_str::<Value>(&stdout(&out)).unwrap()["error"]["status"],
        409
    );
    api.request(
        "DELETE",
        path,
        &["dashboards", "delete", "7", "--yes"],
        Value::Null,
        json!({"message":"Dashboard deleted"}),
    );
    for r in &api.server.state().requests {
        assert_eq!(r.headers["x-logchef-dashboard-schema"], "2");
        assert_eq!(
            r.headers["x-logchef-dashboard-features"],
            "result_frames,formats,result_charts,stat_compare,thresholds,table_rules,column_formats,tabs,free_grid,panel_time,loki_queries"
        );
    }
}

#[test]
fn dashboards_never_export_a_stub_or_advertise_an_unknown_feature() {
    let api = ApiTest::new("unsafe-dashboard");
    let path = "/api/v1/dashboards/7";
    for data in [
        json!({"corrupt":true}),
        json!({"panels_corrupt":true,"panels":{}}),
        json!({"panels":{"panels":[{"locked":true}]}}),
        json!({"panels":{"features":["unknown"]}}),
        json!({"panels":{},"future_field":true}),
    ] {
        api.server.stub("GET", path, Stub::data(data));
        let out = api.invoke(&["dashboards", "export", "7"], "");
        assert!(!out.status.success());
        assert!(stdout(&out).is_empty());
    }
    for body in [
        json!({"name":"D","panels":{}}),
        json!({"revision":1,"name":"D","panels":{"features":["unknown"]}}),
    ] {
        let out = api.invoke(
            &["dashboards", "update", "7", "--output-version", "2"],
            &body.to_string(),
        );
        assert_eq!(out.status.code(), Some(7));
    }
    assert!(api.server.requests_to("PUT", path).is_empty());
}
