use super::Data;
use crate::{Error, Result};
use serde_json::Value;

// A validation error, malformed response or delivery failure may echo the
// submitted credential. Never include the raw response in a diagnostic.
pub(super) fn sanitized<T>(result: Result<Data<T>>, body: &Value) -> Result<Data<T>> {
    let mut data = result.map_err(|err| match err {
        // Reads have no submitted credentials. Keep the server's explanation
        // (for example, that the source does not support stream discovery).
        Error::Api {
            error_type: Some(_),
            ..
        } if body.is_null() => err,
        Error::Api {
            status, error_type, ..
        } => Error::api_with_type(
            status,
            "Server rejected the request. Check the configuration and permissions.",
            error_type,
        ),
        Error::Other(_) => Error::other("Invalid server response"),
        other => other,
    })?;
    let mut secrets = Vec::new();
    for path in [
        "/secret",
        "/connection/password",
        "/connection/auth/password",
        "/connection/auth/token",
    ] {
        if let Some(s) = body.pointer(path).and_then(Value::as_str) {
            secrets.push(s);
        }
    }
    if let Some(headers) = body
        .pointer("/connection/headers")
        .and_then(Value::as_object)
    {
        secrets.extend(headers.values().filter_map(Value::as_str));
    }
    redact(&mut data.raw, &secrets);
    Ok(data)
}

fn redact(value: &mut Value, secrets: &[&str]) {
    match value {
        Value::Object(map) => {
            map.retain(|k, _| {
                !matches!(
                    k.as_str(),
                    "secret" | "password" | "token" | "webhook_url" | "routing_key"
                )
            });
            if let Some(headers) = map.get_mut("headers").and_then(Value::as_object_mut) {
                for value in headers.values_mut() {
                    *value = Value::String(String::new());
                }
            }
            for v in map.values_mut() {
                redact(v, secrets);
            }
        }
        Value::Array(list) => {
            for v in list {
                redact(v, secrets);
            }
        }
        Value::String(s) => {
            for secret in secrets {
                if !secret.is_empty() && s.contains(secret) {
                    *s = s.replace(secret, "[redacted]");
                }
            }
        }
        _ => {}
    }
}
