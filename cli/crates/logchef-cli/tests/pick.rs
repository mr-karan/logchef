//! How a team, source or collection is chosen: in the interactive prompts,
//! run in a real terminal, and by name on the command line. Linux only: the
//! tests place the config under `$HOME/.config/logchef`.
#![cfg(target_os = "linux")]

mod common;

use common::*;
use serde_json::json;
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::mpsc;
use std::time::{Duration, Instant};

/// Two teams, two sources and two collections. The first name of each pair is
/// a prefix of the second.
fn server_with_similar_names() -> FakeServer {
    let server = FakeServer::start(false);
    let named = |id: i64, name: &str| {
        json!({"id": id, "name": name, "source_type": "clickhouse", "is_connected": true,
               "connection": {"database": "logs", "table_name": name}})
    };
    server.stub(
        "GET",
        "/api/v1/me/teams",
        Stub::data(json!([{"id": 1, "name": "api"}, {"id": 2, "name": "api-prod"}])),
    );
    let collection = |id: i64, name: &str| {
        json!({"id": id, "name": name, "created_from_team_id": 2, "source_id": 12,
               "query_language": "logchefql", "editor_mode": "visual",
               "query_content": json!({"version": 2, "content": format!("name=\"{name}\"")}).to_string()})
    };
    server.stub(
        "GET",
        "/api/v1/saved-queries",
        Stub::data(json!([
            collection(21, "errors"),
            collection(22, "errors-prod")
        ])),
    );
    for team in [1, 2] {
        server.stub(
            "GET",
            &format!("/api/v1/teams/{team}/sources"),
            Stub::data(json!([named(11, "api"), named(12, "api-prod")])),
        );
        for source in [11, 12] {
            let base = format!("/api/v1/teams/{team}/sources/{source}");
            server.stub("GET", &base, Stub::data(named(source, "x")));
            server.stub(
                "GET",
                &format!("{base}/schema"),
                Stub::data(json!([{"name": "msg", "type": "String"}])),
            );
            for path in ["logchefql/query", "logs/query"] {
                server.stub(
                    "POST",
                    &format!("{base}/{path}"),
                    Stub::data(json!({"logs": [], "columns": [], "stats": {}})),
                );
            }
        }
    }
    server
}

fn home_for(server: &FakeServer, name: &str) -> TestHome {
    let home = TestHome::new(name);
    home.write_config(&config_with(&server.url, json!({"token": PAT})));
    home
}

fn find_script() -> Option<PathBuf> {
    std::env::split_paths(&std::env::var_os("PATH")?)
        .map(|dir| dir.join("script"))
        .find(|path| path.exists())
}

/// Runs `logchef args` in a terminal and answers each prompt in turn: waits
/// for its text, types the keys, and presses Enter.
fn answer_prompts(home: &TestHome, script: &Path, args: &str, answers: &[(&str, &str)]) {
    let mut cmd = home.command(script);
    cmd.args([
        "-qec",
        &format!("{} {args}", env!("CARGO_BIN_EXE_logchef")),
        "/dev/null",
    ]);
    let mut child = cmd
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
        .unwrap();
    let mut stdin = child.stdin.take().unwrap();
    let mut stdout = child.stdout.take().unwrap();
    let (tx, rx) = mpsc::channel();
    std::thread::spawn(move || {
        let mut buf = [0; 4096];
        while let Ok(n @ 1..) = stdout.read(&mut buf) {
            let _ = tx.send(String::from_utf8_lossy(&buf[..n]).into_owned());
        }
    });
    let deadline = Instant::now() + Duration::from_secs(30);
    let mut screen = String::new();
    let mut read = 0;
    for (prompt, keys) in answers {
        loop {
            if let Some(at) = screen[read..].find(prompt) {
                read += at + prompt.len();
                break;
            }
            if let Ok(text) = rx.recv_timeout(Duration::from_millis(100)) {
                screen.push_str(&text);
            }
            if Instant::now() > deadline {
                let _ = child.kill();
                panic!("logchef {args}: no prompt {prompt:?} in {screen:?}");
            }
        }
        stdin.write_all(format!("{keys}\r").as_bytes()).unwrap();
        stdin.flush().unwrap();
    }
    let out = wait_with_timeout(child, Duration::from_secs(30));
    screen.extend(rx.iter());
    assert!(out.status.success(), "logchef {args}: {screen}");
}

#[test]
fn the_prompts_use_the_chosen_entry_and_not_one_its_name_starts_with() {
    let Some(script) = find_script() else {
        eprintln!("skipping: util-linux `script` is not installed");
        return;
    };
    let team = ("Select team:", "prod");
    let source = ("Select source:", "prod");
    for (args, answers, method, path) in [
        ("sources", vec![team], "GET", "/api/v1/teams/2/sources"),
        (
            "schema",
            vec![team, source],
            "GET",
            "/api/v1/teams/2/sources/12/schema",
        ),
        (
            "query",
            vec![team, source, ("query:", "")],
            "POST",
            "/api/v1/teams/2/sources/12/logchefql/query",
        ),
        (
            "sql",
            vec![team, source, ("Raw query:", "SELECT 1")],
            "POST",
            "/api/v1/teams/2/sources/12/logs/query",
        ),
        (
            "collections",
            vec![team, source, ("Select collection:", "prod")],
            "POST",
            "/api/v1/teams/2/sources/12/logchefql/query",
        ),
    ] {
        let server = server_with_similar_names();
        let home = home_for(&server, "pick");
        answer_prompts(&home, &script, args, &answers);
        let requests = server.requests_to(method, path);
        let seen: Vec<String> = server
            .state()
            .requests
            .iter()
            .map(|r| r.path.clone())
            .collect();
        assert_eq!(requests.len(), 1, "logchef {args} requested {seen:?}");
        if args == "collections" {
            assert_eq!(requests[0].json()["query"], "name=\"errors-prod\"");
        }
    }
}

#[test]
fn a_name_on_the_command_line_matches_whole_names_only() {
    let server = server_with_similar_names();
    let home = home_for(&server, "whole-name");
    let schema = |team: &str, source: &str| {
        let mut cmd = home.logchef();
        cmd.args(["schema", "-t", team, "-S", source]);
        run(cmd)
    };

    assert_success(&schema("api", "API"));
    assert_eq!(
        server
            .requests_to("GET", "/api/v1/teams/1/sources/11/schema")
            .len(),
        1
    );
    let out = schema("api-p", "api");
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("Team 'api-p' not found"),
        "{}",
        stderr(&out)
    );
    let out = schema("api", "api-p");
    assert!(!out.status.success());
    assert!(
        stderr(&out).contains("Source 'api-p' not found"),
        "{}",
        stderr(&out)
    );
}

#[test]
fn an_exact_name_wins_over_one_that_differs_in_case() {
    let server = server_with_similar_names();
    server.stub(
        "GET",
        "/api/v1/me/teams",
        Stub::data(json!([{"id": 1, "name": "Prod"}, {"id": 2, "name": "prod"}])),
    );
    for version in ["1", "2"] {
        let home = home_for(&server, "exact-case");
        let sources = |team: &str| {
            let mut cmd = home.logchef();
            cmd.args(["--output-version", version, "sources", "-t", team]);
            run(cmd)
        };
        let before = server.requests_to("GET", "/api/v1/teams/2/sources").len();
        let out = sources("prod");
        assert_success(&out);
        assert_eq!(stderr(&out), "");
        assert_eq!(
            server.requests_to("GET", "/api/v1/teams/2/sources").len(),
            before + 1,
            "output version {version}"
        );
    }

    let home = home_for(&server, "first-match");
    let mut cmd = home.logchef();
    cmd.args(["sources", "-t", "PROD"]);
    let out = run(cmd);
    assert_success(&out);
    let warning = stderr(&out);
    assert!(warning.contains("Using Prod (ID 1)"), "{warning}");
    assert!(warning.contains("prod (ID 2)"), "{warning}");
}
