#![cfg(target_os = "linux")]
mod common;
use common::*;
use serde_json::{Value, json};

const PATH: &str = "/api/v1/notification-destinations";
#[test]
fn secret_file_and_stdin_stay_out_of_output() {
    let api = ApiTest::new("destination");
    let file = api.home.config_dir().join("secret");
    let body = api.home.config_dir().join("definition");
    std::fs::write(&file, "private-value\r\n").unwrap();
    std::fs::write(&body, r#"{"name":"hook"}"#).unwrap();
    api.server.stub(
        "POST",
        PATH,
        Stub::data(json!({"id":3,"secret":"private-value","message":"contains private-value"})),
    );
    for (args, input) in [
        (
            vec!["--secret-file", file.to_str().unwrap()],
            r#"{"name":"hook"}"#,
        ),
        (
            vec!["-f", body.to_str().unwrap(), "--secret-stdin"],
            "private-value\n",
        ),
        (vec![], r#"{"name":"hook","secret":"private-value"}"#),
    ] {
        let out = api.invoke(
            &[&["destinations", "create", "--debug"][..], &args].concat(),
            input,
        );
        assert_success(&out);
        assert!(!stdout(&out).contains("private-value") && !stderr(&out).contains("private-value"));
        assert_eq!(
            api.server.requests_to("POST", PATH).last().unwrap().json(),
            json!({"name":"hook","secret":"private-value"})
        );
    }
    api.server.stub(
        "POST",
        PATH,
        Stub::json(
            400,
            json!({"status":"error","message":"private-value","error_type":"ValidationError"}),
        ),
    );
    let out = api.invoke(
        &["destinations", "create", "--output-version", "2"],
        r#"{"secret":"private-value"}"#,
    );
    assert_eq!(out.status.code(), Some(7));
    assert!(!stdout(&out).contains("private-value") && !stderr(&out).contains("private-value"));
    assert!(stdout(&out).contains("ValidationError"));
}

#[test]
fn update_keeps_the_saved_secret_and_test_sends_the_id() {
    let api = ApiTest::new("destination-update");
    let path = &format!("{PATH}/3");
    api.server.stub(
        "GET",
        PATH,
        Stub::data(json!([{"id":3,"name":"hook","secret":"never-print"}])),
    );
    let updated = api.request(
        "PUT",
        path,
        &["destinations", "update", "3", "--output-version", "2"],
        json!({"name":"new"}),
        json!({"id":3,"name":"new"}),
    );
    assert_eq!(updated["changes"]["name"]["from"], "hook");
    let test = &format!("{PATH}/test");
    api.server
        .stub("POST", test, Stub::data(json!({"ok":true})));
    let out = api.invoke(
        &["destinations", "test", "--id", "3", "--output-version", "2"],
        "",
    );
    assert_success(&out);
    assert_eq!(
        api.server.requests_to("POST", test)[0].json(),
        json!({"id":3})
    );
    assert_eq!(
        serde_json::from_str::<Value>(&stdout(&out)).unwrap()["action"],
        "sent"
    );
    api.request(
        "POST",
        test,
        &["destinations", "test"],
        json!({"type":"email"}),
        json!({"ok":true}),
    );
    api.request(
        "DELETE",
        path,
        &["destinations", "delete", "3", "--yes"],
        Value::Null,
        json!({}),
    );
}

#[test]
fn invalid_secret_sources_never_reach_the_server() {
    let api = ApiTest::new("bad-secret");
    for (flags, code) in [
        (vec!["--secret", "private-value"], 2),
        (vec!["--secret-stdin"], 7),
        (vec!["--secret-file", "/dev/null"], 7),
    ] {
        let out = api.invoke(
            &[
                &["destinations", "create", "--output-version", "2"][..],
                &flags,
            ]
            .concat(),
            r#"{"secret":"private-value"}"#,
        );
        assert_eq!(out.status.code(), Some(code));
        assert!(!stdout(&out).contains("private-value") && !stderr(&out).contains("private-value"));
    }
    assert!(api.server.state().requests.is_empty());
}
