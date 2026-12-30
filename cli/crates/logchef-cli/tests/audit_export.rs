#![cfg(target_os = "linux")]
mod common;
use common::*;
use std::{
    io::{BufRead, BufReader, Write},
    net::TcpListener,
};

#[test]
fn export_preserves_ndjson_on_stdout_and_disk() {
    let home = TestHome::new("audit-export");
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    home.write_config(&config_with(
        &format!("http://{}", listener.local_addr().unwrap()),
        serde_json::json!({"token":PAT}),
    ));
    let server = std::thread::spawn(move || {
        for _ in 0..2 {
            let (mut stream, _) = listener.accept().unwrap();
            let mut reader = BufReader::new(&stream);
            let mut line = String::new();
            reader.read_line(&mut line).unwrap();
            assert_eq!(
                line,
                "GET /api/v1/admin/audit-events/export?action=query.run&team_id=2&order=asc HTTP/1.1\r\n"
            );
            for line in reader.lines() {
                if line.unwrap().is_empty() {
                    break;
                }
            }
            write!(stream,"HTTP/1.1 200 OK\r\nContent-Type: application/x-ndjson\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n").unwrap();
            for part in ["{\"id\":1}\n{\"", "id\":2}\n"] {
                write!(stream, "{:x}\r\n{part}\r\n", part.len()).unwrap();
            }
            write!(stream, "0\r\n\r\n").unwrap();
        }
    });
    let path = home.config_dir().join("events.ndjson");
    for file in [false, true] {
        let mut command = home.logchef();
        command.args([
            "audit",
            "export",
            "--team-id",
            "2",
            "--order",
            "asc",
            "--action",
            "query.run",
        ]);
        if file {
            command.arg("--out").arg(&path);
        }
        let out = run(command);
        assert_success(&out);
        let lines = if file {
            assert!(stdout(&out).is_empty());
            std::fs::read_to_string(&path).unwrap()
        } else {
            stdout(&out)
        };
        assert_eq!(lines, "{\"id\":1}\n{\"id\":2}\n");
    }
    server.join().unwrap();
}
