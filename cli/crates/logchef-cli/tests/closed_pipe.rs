//! `logchef … | head`: the reader goes away before the output ends. Linux
//! only: the tests place the config under `$HOME/.config/logchef`.
#![cfg(target_os = "linux")]

mod common;

use common::*;
use serde_json::json;
use std::io::Read;
use std::process::Stdio;
use std::time::Duration;

#[test]
fn a_closed_output_pipe_ends_the_command_quietly() {
    let server = FakeServer::start(false);
    // More than a pipe holds, so the command is still writing at the close.
    let logs: Vec<_> = (0..5000)
        .map(|i| json!({"msg": format!("{i} {}", "x".repeat(200))}))
        .collect();
    server.state().query_logs = logs;
    server.stub(
        "POST",
        "/api/v1/teams/1/sources/2/logs/export",
        Stub::data(json!("x".repeat(1_000_000))),
    );
    let home = TestHome::new("closed-pipe");
    home.write_config(&config_with(&server.url, json!({"token": PAT})));
    for args in [
        &["query", "-t", "1", "-S", "2"][..],
        &["query", "-t", "1", "-S", "2", "--output", "json"],
        &["query", "-t", "1", "-S", "2", "--output", "jsonl"],
        &["query", "-t", "1", "-S", "2", "--output", "msg"],
        &[
            "sql", "SELECT 1", "-t", "1", "-S", "2", "--stream", "--output", "jsonl",
        ],
        &["completions", "bash"],
    ] {
        let mut cmd = home.logchef();
        let mut child = cmd
            .args(args)
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .spawn()
            .unwrap();
        let mut start = [0; 1];
        let read = child.stdout.take().unwrap().read(&mut start).unwrap();
        assert_eq!(read, 1, "{args:?} printed nothing");
        let out = wait_with_timeout(child, Duration::from_secs(30));
        assert_eq!(stderr(&out), "", "{args:?}");
        assert_eq!(out.status.code(), Some(141), "{args:?}");
    }
}
