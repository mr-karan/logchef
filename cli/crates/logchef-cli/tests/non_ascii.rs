//! Tables with names and descriptions in other scripts than ASCII. Linux
//! only: the tests place the config under `$HOME/.config/logchef`.
#![cfg(target_os = "linux")]

mod common;

use common::*;
use serde_json::json;

/// 60 characters of 3 bytes each, so a cut at a fixed byte falls inside one.
fn long_name() -> String {
    "ab".to_string() + &"支".repeat(58)
}

#[test]
fn tables_cut_long_non_ascii_text_at_a_character() {
    let text = long_name();
    let server = FakeServer::start(false);
    server.stub(
        "GET",
        "/api/v1/me/teams",
        Stub::data(json!([{"id": 1, "name": text, "description": text, "role": text}])),
    );
    server.stub(
        "GET",
        "/api/v1/teams/1/sources",
        Stub::data(json!([{"id": 2, "name": text, "description": text,
            "connection": {"database": text, "table_name": "t"}}])),
    );
    server.stub(
        "GET",
        "/api/v1/saved-queries",
        Stub::data(
            json!([{"id": 3, "name": text, "description": text, "source_name": text,
            "created_from_team_id": 1, "source_id": 2, "query_language": "logchefql",
            "editor_mode": "visual", "query_content": "{}"}]),
        ),
    );
    server.stub(
        "GET",
        "/api/v1/me/query-history",
        Stub::data(
            json!([{"id": 4, "team_id": 1, "source_id": 2, "query_text": text,
            "query_language": "logchefql", "duration_ms": 1, "row_count": 1,
            "created_at": "2026-01-01T00:00:00Z"}]),
        ),
    );
    let home = TestHome::new("non-ascii");
    home.write_config(&config_with(&server.url, json!({"token": PAT})));
    for args in [
        &["teams"][..],
        &["sources", "-t", "1"],
        &["collections", "-t", "1", "-S", "2"],
        &["saved-queries"],
        &["history", "--output", "table"],
    ] {
        let mut cmd = home.logchef();
        cmd.args(args);
        let out = run(cmd);
        assert!(out.status.success(), "{args:?}: {}", stderr(&out));
        assert!(stdout(&out).contains("支…"), "{args:?}: {}", stdout(&out));
    }
}

#[test]
fn config_list_and_show_cut_a_non_ascii_server_url_and_token_at_a_character() {
    let home = TestHome::new("non-ascii-config");
    let url = format!("https://{}", long_name());
    home.write_config(&config_with(&url, json!({"token": long_name()})));
    for args in [["config", "list"], ["config", "show"]] {
        let mut cmd = home.logchef();
        cmd.args(args);
        let out = run(cmd);
        assert!(out.status.success(), "{args:?}: {}", stderr(&out));
    }
}
