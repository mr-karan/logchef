use super::{Client, Data};
use crate::{Error, Result};
use chrono::{DateTime, Utc};
use serde_json::{Value, json};

pub enum SourceDetail {
    Show,
    Stats(bool),
    Activity(bool),
    StreamFields,
}

impl Client {
    pub async fn server_meta(&self) -> Result<Data<Value>> {
        self.get_data("/api/v1/meta").await
    }

    pub async fn source_detail(
        &self,
        team: i64,
        id: i64,
        detail: SourceDetail,
    ) -> Result<Data<Value>> {
        let (suffix, refresh) = match detail {
            SourceDetail::Show => ("", false),
            SourceDetail::Stats(refresh) => ("/stats", refresh),
            SourceDetail::Activity(refresh) => ("/activity", refresh),
            SourceDetail::StreamFields => ("/logs/stream-fields", false),
        };
        let query = if refresh { "?refresh=true" } else { "" };
        self.get_data(&format!("/api/v1/teams/{team}/sources/{id}{suffix}{query}"))
            .await
    }

    pub async fn log_context(&self, team: i64, id: i64, body: &Value) -> Result<Data<Value>> {
        self.post_data(
            &format!("/api/v1/teams/{team}/sources/{id}/logs/context"),
            body,
        )
        .await
    }

    pub async fn cancel_query(&self, team: i64, id: i64, query: &str) -> Result<Data<Value>> {
        if query.is_empty() || matches!(query, "." | "..") || query.contains('/') {
            return Err(Error::invalid_input("Expected a query ID"));
        }
        let query = urlencoding::encode(query);
        self.post_data(
            &format!("/api/v1/teams/{team}/sources/{id}/logs/query/{query}/cancel"),
            &json!({}),
        )
        .await
    }

    pub async fn all_field_values(
        &self,
        team: i64,
        id: i64,
        start: DateTime<Utc>,
        end: DateTime<Utc>,
        limit: u32,
        query: Option<&str>,
    ) -> Result<Data<Value>> {
        let mut params = url::form_urlencoded::Serializer::new(String::new());
        params
            .append_pair("start_time", &start.to_rfc3339())
            .append_pair("end_time", &end.to_rfc3339())
            .append_pair("timezone", "UTC")
            .append_pair("limit", &limit.to_string());
        if let Some(q) = query {
            params.append_pair("logchefql", q);
        }
        self.get_data(&format!(
            "/api/v1/teams/{team}/sources/{id}/fields/values?{}",
            params.finish()
        ))
        .await
    }
}
