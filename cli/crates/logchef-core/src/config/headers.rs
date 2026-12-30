use crate::error::{Error, Result};
use reqwest::header::{HeaderMap, HeaderName, HeaderValue};
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;

/// Headers a context adds to every request to its server, for example for a
/// reverse proxy that authenticates clients. The values may be secrets, so
/// `Debug` and every error name only the header.
#[derive(Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(try_from = "BTreeMap<String, String>")]
pub struct ExtraHeaders(BTreeMap<String, String>);

/// Headers the CLI or its HTTP library sets. An extra header with one of these
/// names would replace the sign-in or corrupt the request.
const RESERVED: [&str; 12] = [
    "authorization",
    "accept-encoding",
    "connection",
    "content-encoding",
    "content-length",
    "content-type",
    "host",
    "idempotency-key",
    "te",
    "transfer-encoding",
    "upgrade",
    "user-agent",
];

impl ExtraHeaders {
    /// Adds a header, or replaces the one with this name in any letter case.
    pub fn set(&mut self, name: &str, value: &str) -> Result<()> {
        let (name, value) = (name.trim(), value.trim());
        parse(name, value)?;
        self.remove(name);
        self.0.insert(name.to_owned(), value.to_owned());
        Ok(())
    }

    /// Reports whether the header was there.
    pub fn remove(&mut self, name: &str) -> bool {
        let before = self.0.len();
        self.0.retain(|n, _| !n.eq_ignore_ascii_case(name.trim()));
        self.0.len() != before
    }

    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }

    pub fn names(&self) -> impl Iterator<Item = &str> {
        self.0.keys().map(String::as_str)
    }

    pub(crate) fn to_map(&self) -> Result<HeaderMap> {
        self.0.iter().map(|(n, v)| parse(n, v)).collect()
    }
}

fn parse(name: &str, value: &str) -> Result<(HeaderName, HeaderValue)> {
    let header = HeaderName::from_bytes(name.as_bytes())
        .map_err(|_| Error::config(format!("'{name}' is not a valid header name")))?;
    if RESERVED.contains(&header.as_str()) || header.as_str().starts_with("x-logchef-") {
        return Err(Error::config(format!(
            "The CLI sets the {name} header itself, so it cannot be an extra header"
        )));
    }
    let mut value = HeaderValue::from_str(value)
        .map_err(|_| Error::config(format!("The value of header {name} is not valid")))?;
    value.set_sensitive(true);
    Ok((header, value))
}

impl TryFrom<BTreeMap<String, String>> for ExtraHeaders {
    type Error = Error;

    fn try_from(headers: BTreeMap<String, String>) -> Result<Self> {
        let mut out = Self::default();
        for (name, value) in &headers {
            out.set(name, value)?;
        }
        Ok(out)
    }
}

impl std::fmt::Debug for ExtraHeaders {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_list().entries(self.0.keys()).finish()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn names_are_case_insensitive_and_values_stay_out_of_debug_output() {
        let mut headers = ExtraHeaders::default();
        headers.set("X-Proxy-Key", "one-secret").unwrap();
        headers.set("x-proxy-key", " two-secret ").unwrap();
        assert_eq!(headers.names().collect::<Vec<_>>(), ["x-proxy-key"]);
        assert_eq!(headers.to_map().unwrap()["x-proxy-key"], "two-secret");
        assert!(!format!("{headers:?}{:?}", headers.to_map()).contains("secret"));
        assert!(headers.remove("X-PROXY-KEY"));
        assert!(headers.is_empty());
    }

    #[test]
    fn bad_and_reserved_headers_are_refused_without_the_value() {
        let mut headers = ExtraHeaders::default();
        for (name, value) in [
            ("", "s3cret"),
            ("X Proxy", "s3cret"),
            ("X-Proxy", "s3cret\r\nX-Other: 1"),
            ("Authorization", "s3cret"),
            ("content-type", "s3cret"),
            ("X-Logchef-Approval-ID", "s3cret"),
        ] {
            let err = headers.set(name, value).unwrap_err().to_string();
            assert!(!err.contains("s3cret"), "{err}");
        }
        assert!(headers.is_empty());
        assert!(serde_json::from_str::<ExtraHeaders>(r#"{"Host":"x"}"#).is_err());
    }
}
