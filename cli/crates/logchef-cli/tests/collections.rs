#![cfg(target_os = "linux")]

mod common;
use common::*;
use serde_json::{Value, json};

#[test]
fn collections_manage_the_library_and_preserve_the_legacy_list() {
    let api = ApiTest::new("collection-crud");
    let list = "/api/v1/collections";
    let path = "/api/v1/collections/7";
    let data = json!({"name":"HTTP","id":7,"caller_role":"owner","item_count":0,"future":42});
    let created = api.request(
        "POST",
        list,
        &["collections", "create"],
        json!({"name":"HTTP"}),
        data.clone(),
    );
    assert_eq!(created, data);
    assert_eq!(
        api.request(
            "GET",
            list,
            &["collections", "list"],
            Value::Null,
            json!([data])
        ),
        json!([data])
    );
    assert_eq!(
        api.request(
            "GET",
            path,
            &["collections", "get", "HTTP"],
            Value::Null,
            data.clone()
        ),
        data
    );
    api.request(
        "PUT",
        path,
        &["collections", "update", "7"],
        json!({"name":"Demo","description":"Test"}),
        data,
    );
    api.request(
        "DELETE",
        path,
        &["collections", "delete", "7", "--yes"],
        Value::Null,
        json!({"message":"Collection deleted"}),
    );
    assert!(
        api.server
            .requests_to("GET", "/api/v1/saved-queries")
            .is_empty()
    );
    api.server
        .stub("GET", "/api/v1/saved-queries", Stub::data(json!([])));
    let out = api.invoke(&["collections", "-t1", "-S2", "--output-version", "2"], "");
    assert_success(&out);
    assert!(stderr(&out).contains("Deprecated"));
    assert_eq!(
        api.server.requests_to("GET", "/api/v1/saved-queries")[0].path,
        "/api/v1/saved-queries?source_id=2"
    );
}

#[test]
fn collections_list_add_update_and_remove_links_and_access() {
    let api = ApiTest::new("collection-access");
    for (group, body, row, update) in [
        (
            "items",
            json!({"saved_query_id":9,"kind":"pin","sort_order":1}),
            json!({"query":{"id":9,"name":"Errors"},"kind":"pin","runnable":true}),
            Some(json!({"kind":"managed"})),
        ),
        (
            "members",
            json!({"user_id":9,"role":"member"}),
            json!({"user_id":9,"role":"member"}),
            Some(json!({"role":"editor"})),
        ),
        (
            "teams",
            json!({"team_id":9}),
            json!({"team_id":9,"team_name":"HTTP"}),
            None,
        ),
    ] {
        let path = format!("/api/v1/collections/7/{group}");
        let child = format!("{path}/9");
        assert_eq!(
            api.request(
                "GET",
                &path,
                &["collections", group, "7"],
                Value::Null,
                json!([row])
            ),
            json!([row])
        );
        let response = if group == "items" {
            json!({"saved_query_id":9,"collection_id":7,"kind":"pin"})
        } else {
            json!({"message":"Added"})
        };
        let added = api.request(
            "POST",
            &path,
            &["collections", group, "add", "7", "--output-version", "2"],
            body,
            response.clone(),
        );
        assert_eq!(added["data"], response);
        if group == "items" {
            assert_eq!(
                added["action"], "unchanged",
                "200 means this link already exists"
            );
        }
        if let Some(update) = update {
            let result = if group == "items" {
                json!({"saved_query_id":9,"collection_id":7,"kind":"managed"})
            } else {
                json!({"message":"Member role updated"})
            };
            let out = api.request(
                "PUT",
                &child,
                &[
                    "collections",
                    group,
                    "update",
                    "7",
                    "9",
                    "--output-version",
                    "2",
                ],
                update,
                result.clone(),
            );
            assert_eq!(out["data"], result);
            assert_eq!(
                out["changes"],
                if group == "items" {
                    json!({"kind":{"from":"pin","to":"managed"}})
                } else {
                    json!({"role":{"from":"member","to":"editor"}})
                }
            );
        }
        api.request(
            "DELETE",
            &child,
            &["collections", group, "remove", "7", "9", "--yes"],
            Value::Null,
            json!({"message":"Removed"}),
        );
    }
}
