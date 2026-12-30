use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use std::collections::HashMap;

#[derive(Debug, Deserialize)]
pub struct ApiResponse<T> {
    pub status: String,
    pub data: T,
}

#[derive(Debug, Deserialize)]
pub struct ApiErrorResponse {
    pub status: String,
    pub message: String,
    #[serde(default)]
    pub error_type: Option<String>,
    #[serde(default)]
    pub approval_id: Option<String>,
    #[serde(default)]
    pub approval_url: Option<String>,
}

#[derive(Debug, Deserialize)]
pub struct MetaResponse {
    pub status: String,
    pub data: MetaData,
}

#[derive(Debug, Default, Deserialize)]
pub struct MetaCapabilities {
    #[serde(default)]
    pub alert_dry_run: bool,
}

#[derive(Debug, Deserialize)]
pub struct MetaData {
    pub version: String,
    #[serde(default)]
    pub build_info: Option<String>,
    /// The Logchef OAuth issuer. Absent when the server is older or has
    /// `auth.oauth` disabled; the CLI then cannot sign in.
    #[serde(default)]
    pub oauth_issuer: Option<String>,
    /// The base URL of the web UI, for browser links. It can differ from the
    /// API URL the CLI talks to (a UI host behind an SSO proxy and an API
    /// host without it). Absent on older servers; links then use the API URL.
    #[serde(default)]
    pub ui_url: Option<String>,
    /// Optional API capabilities advertised by the server. Absent on older servers.
    #[serde(default)]
    pub capabilities: MetaCapabilities,
}

#[derive(Debug, Deserialize)]
pub struct UserData {
    pub user: User,
    #[serde(default)]
    pub auth_method: Option<String>,
    /// Present for API token and OAuth callers.
    #[serde(default)]
    pub auth: Option<MeAuth>,
}

#[derive(Debug, Deserialize)]
pub struct MeAuth {
    pub method: String,
    #[serde(default)]
    pub scopes: Vec<String>,
    #[serde(default)]
    pub write_scopes: Vec<String>,
    #[serde(default)]
    pub write_expires_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub expired_write_scopes: Vec<String>,
    #[serde(default)]
    pub expires_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub client_id: Option<String>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct User {
    pub id: i64,
    pub email: String,
    #[serde(default)]
    pub full_name: Option<String>,
    pub role: String,
    #[serde(default)]
    pub status: Option<String>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Team {
    pub id: i64,
    pub name: String,
    #[serde(default)]
    pub description: Option<String>,
    #[serde(default)]
    pub role: Option<String>,
    #[serde(default)]
    pub member_count: Option<i32>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Source {
    pub id: i64,
    pub name: String,
    #[serde(default, rename = "_meta_ts_field")]
    pub meta_ts_field: Option<String>,
    #[serde(default)]
    pub description: Option<String>,
    #[serde(default = "default_source_type")]
    pub source_type: String,
    #[serde(default)]
    pub connection: Option<SourceConnection>,
    #[serde(default)]
    pub is_connected: bool,
}

#[derive(Debug, Clone, Deserialize)]
pub struct SourceConnection {
    #[serde(default)]
    pub host: Option<String>,
    #[serde(default)]
    pub database: Option<String>,
    #[serde(default)]
    pub table_name: Option<String>,
    #[serde(default)]
    pub base_url: Option<String>,
}

impl Source {
    /// Returns the database.table_name reference if both are available.
    pub fn table_ref(&self) -> Option<String> {
        self.connection
            .as_ref()
            .and_then(|c| match (&c.database, &c.table_name) {
                (Some(db), Some(table)) => Some(format!("{}.{}", db, table)),
                _ => None,
            })
    }

    pub fn target_ref(&self) -> Option<String> {
        match self.source_type.as_str() {
            "victorialogs" | "loki" => self
                .connection
                .as_ref()
                .and_then(|c| c.base_url.as_ref())
                .map(|base_url| base_url.to_string()),
            _ => self.table_ref(),
        }
    }

    pub fn source_type_label(&self) -> &'static str {
        match self.source_type.as_str() {
            "victorialogs" => "VictoriaLogs",
            "loki" => "Loki",
            _ => "ClickHouse",
        }
    }

    pub fn display_target(&self) -> String {
        if let Some(target) = self.target_ref() {
            format!("{} [{}]", target, self.source_type_label())
        } else {
            self.source_type_label().to_string()
        }
    }

    pub fn display_name(&self) -> String {
        format!("{} ({})", self.name, self.display_target())
    }
}

fn default_source_type() -> String {
    "clickhouse".to_string()
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Column {
    pub name: String,
    #[serde(rename = "type")]
    pub column_type: String,
    #[serde(default)]
    pub description: Option<String>,
}

#[derive(Debug, Serialize)]
pub struct QueryRequest {
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub variables: Vec<TemplateVariable>,
    pub query: String,
    pub start_time: String,
    pub end_time: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub timezone: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<u32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub query_timeout: Option<u32>,
    /// The bucket size of a `by time` aggregation key that has no window of
    /// its own, such as `5m`.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub interval: Option<String>,
}

#[derive(Debug, Serialize)]
pub struct SqlQueryRequest {
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub variables: Vec<TemplateVariable>,
    pub query_text: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<u32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub timezone: Option<String>,
    /// With `end_time`, the range of `{{__from}}`, `{{__to}}` and `{{__time_filter}}`.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub start_time: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub end_time: Option<String>,
    /// The bucket size that `{{__interval}}` renders, such as `24h`.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub interval: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub query_timeout: Option<u32>,
}

impl SqlQueryRequest {
    pub fn new(
        query_text: String,
        variables: Vec<TemplateVariable>,
        limit: Option<u32>,
        query_timeout: Option<u32>,
        range: (DateTime<Utc>, DateTime<Utc>),
        configured_tz: Option<&str>,
    ) -> Self {
        let tz = crate::timerange::resolve_timezone(configured_tz);
        Self {
            query_text,
            interval: None,
            variables,
            limit,
            query_timeout,
            start_time: Some(range.0.to_rfc3339_opts(chrono::SecondsFormat::AutoSi, true)),
            end_time: Some(range.1.to_rfc3339_opts(chrono::SecondsFormat::AutoSi, true)),
            timezone: Some(tz.to_string()),
        }
    }
}

#[derive(Debug, Serialize)]
pub struct ExportSqlRequest {
    pub raw_sql: String,
    pub format: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<u32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub query_timeout: Option<u32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub timezone: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub start_time: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub end_time: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub interval: Option<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub variables: Vec<TemplateVariable>,
}

#[derive(Debug, Deserialize)]
pub struct ExportJobResponse {
    pub id: String,
    pub status: String,
    #[serde(default)]
    pub format: Option<String>,
    #[serde(default)]
    pub file_name: Option<String>,
    #[serde(default)]
    pub error_message: Option<String>,
    #[serde(default)]
    pub rows_exported: Option<i64>,
    #[serde(default)]
    pub bytes_written: Option<i64>,
    #[serde(default)]
    pub download_url: Option<String>,
}

#[derive(Debug, Serialize)]
pub struct TranslateRequest {
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub variables: Vec<TemplateVariable>,
    pub query: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub start_time: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub end_time: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub timezone: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<u32>,
    /// The bucket size of a `by time` aggregation key that has no window of
    /// its own, such as `5m`.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub interval: Option<String>,
}

#[derive(Debug, Deserialize)]
pub struct TranslateResponse {
    #[serde(default)]
    pub sql: String,
    #[serde(default)]
    pub full_sql: String,
    #[serde(default)]
    pub generated_query: String,
    #[serde(default)]
    pub generated_query_language: Option<String>,
    #[serde(default)]
    pub valid: bool,
    #[serde(default)]
    pub error: Option<QueryParseError>,
    #[serde(default)]
    pub aggregation: Option<AggregationInfo>,
    /// Problems with a valid query, such as a comparison that never matches.
    /// Servers before v2.8.2 send none, and up to v2.8.2 send null.
    #[serde(default, deserialize_with = "super::null_as_default")]
    pub warnings: Vec<String>,
}

impl TranslateResponse {
    /// Why the query is not valid, in the server's words.
    pub fn error_message(&self) -> &str {
        self.error
            .as_ref()
            .map_or("invalid LogchefQL query", |error| &error.message)
    }

    /// The most complete generated query available: the full executable SQL
    /// when a time range was supplied, otherwise the filter-only translation
    /// (ClickHouse) or the native query (VictoriaLogs).
    pub fn generated_query(&self) -> &str {
        if !self.full_sql.is_empty() {
            &self.full_sql
        } else if !self.generated_query.is_empty() {
            &self.generated_query
        } else {
            &self.sql
        }
    }

    /// Human-readable label for the generated query language.
    pub fn language_label(&self) -> &'static str {
        match self.generated_query_language.as_deref() {
            Some("logsql") => "LogsQL",
            Some("logql") => "LogQL",
            Some("clickhouse-sql") => "ClickHouse SQL",
            _ => "query",
        }
    }
}

#[derive(Debug, Serialize)]
pub struct ValidateRequest {
    pub query: String,
}

#[derive(Debug, Deserialize)]
pub struct ValidateResponse {
    #[serde(default)]
    pub valid: bool,
    #[serde(default)]
    pub error: Option<QueryParseError>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct QueryParseError {
    #[serde(default)]
    pub code: String,
    pub message: String,
    #[serde(default)]
    pub position: Option<QueryParsePosition>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct QueryParsePosition {
    pub line: i32,
    pub column: i32,
}

#[derive(Debug, Serialize)]
pub struct HistogramRequest {
    pub query_text: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub start_timestamp: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub end_timestamp: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub window: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub group_by: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub timezone: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<u32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub query_timeout: Option<u32>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub variables: Vec<TemplateVariable>,
}

#[derive(Debug, Serialize, Deserialize)]
pub struct HistogramResponse {
    #[serde(default)]
    pub granularity: String,
    #[serde(default)]
    pub data: Vec<HistogramBucket>,
    #[serde(default)]
    pub notice: Option<String>,
}

#[derive(Debug, Serialize, Deserialize)]
pub struct HistogramBucket {
    pub bucket: String,
    #[serde(default)]
    pub log_count: i64,
    #[serde(default)]
    pub group_value: Option<String>,
}

#[derive(Debug, Serialize, Deserialize)]
pub struct FieldValuesResult {
    #[serde(default)]
    pub field_name: String,
    #[serde(default)]
    pub field_type: String,
    #[serde(default)]
    pub is_low_cardinality: bool,
    #[serde(default)]
    pub values: Vec<FieldValueInfo>,
    #[serde(default)]
    pub total_distinct: i64,
}

#[derive(Debug, Serialize, Deserialize)]
pub struct FieldValueInfo {
    pub value: String,
    #[serde(default)]
    pub count: i64,
}

/// Query parameters for [`crate::api::Client::get_field_values`]. The field
/// `type` (from the source schema) and an RFC3339 `start`/`end` window are
/// required by the server for performance.
pub struct FieldValuesQuery<'a> {
    pub field_name: &'a str,
    pub field_type: &'a str,
    pub start: &'a str,
    pub end: &'a str,
    pub timezone: &'a str,
    pub limit: u32,
}

#[derive(Debug, Deserialize)]
pub struct QueryResponse {
    #[serde(default)]
    pub logs: Vec<LogEntry>,
    #[serde(default)]
    pub data: Vec<LogEntry>,
    #[serde(default)]
    pub columns: Vec<Column>,
    #[serde(default)]
    pub stats: QueryStats,
    #[serde(default)]
    pub query_id: Option<String>,
    #[serde(default)]
    pub generated_sql: Option<String>,
    #[serde(default)]
    pub generated_query: Option<String>,
    #[serde(default)]
    pub generated_query_language: Option<String>,
    #[serde(default)]
    pub error: Option<String>,
    /// Present when the LogchefQL query aggregates: the rows are the result
    /// rows, not log rows.
    #[serde(default)]
    pub aggregation: Option<AggregationInfo>,
}

/// The result of an aggregated LogchefQL query, as the server describes it.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AggregationInfo {
    /// `scalar`, `grouped`, `timeseries` or `grouped_timeseries`.
    pub shape: String,
    /// Time first, then group keys, then values, each in written order.
    pub columns: Vec<AggregationColumn>,
    /// The bucket window in use, such as `5m`. Empty without a time key.
    #[serde(default)]
    pub interval: String,
    /// The query's own `limit` stage, or 0.
    #[serde(default)]
    pub limit: u32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AggregationColumn {
    pub name: String,
    /// `time`, `group` or `value`.
    pub role: String,
    #[serde(rename = "type")]
    pub column_type: String,
}

impl QueryResponse {
    pub fn entries(&self) -> &[LogEntry] {
        if !self.logs.is_empty() {
            &self.logs
        } else {
            &self.data
        }
    }

    pub fn generated_query(&self) -> Option<&str> {
        self.generated_query
            .as_deref()
            .or(self.generated_sql.as_deref())
    }

    pub fn generated_query_language(&self) -> Option<&str> {
        self.generated_query_language
            .as_deref()
            .or_else(|| self.generated_sql.as_ref().map(|_| "clickhouse-sql"))
    }
}

pub type LogEntry = HashMap<String, serde_json::Value>;

#[derive(Debug, Default, Serialize, Deserialize)]
pub struct QueryStats {
    #[serde(default, deserialize_with = "whole_millis")]
    pub execution_time_ms: i64,
    #[serde(default)]
    pub rows_read: i64,
    #[serde(default)]
    pub bytes_read: i64,
    /// The bound that set the row limit: `statement`, `request`, `default`
    /// or `max`. Servers before the LIMIT rule omit it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limit_source: Option<String>,
    /// Whether rows were cut: `none`, `rows`, `bytes` or `unknown`. Servers
    /// before the LIMIT rule omit it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub truncation: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SavedQuery {
    pub id: i64,
    pub source_id: i64,
    #[serde(default)]
    pub created_from_team_id: Option<i64>,
    pub name: String,
    #[serde(default)]
    pub description: Option<String>,
    pub query_language: String,
    pub editor_mode: String,
    pub query_content: String,
    #[serde(default)]
    pub is_bookmarked: bool,
    #[serde(default)]
    pub created_by: Option<i64>,
    #[serde(default)]
    pub created_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub updated_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub source_name: Option<String>,
}

/// The list route's response: the views the caller can see for one team and
/// source, and the view the default rules pick (personal, then team, then
/// source default).
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SavedViewList {
    pub views: Vec<SavedView>,
    pub default_view_id: Option<i64>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SavedView {
    pub id: i64,
    pub name: String,
    /// `personal`, `team` or `source`.
    pub scope: String,
    /// The default of its own scope, which is not always the one the
    /// default rules pick.
    #[serde(default)]
    pub is_default: bool,
    /// The definition as sent. Each key other than `version` is a part of
    /// the Explorer that the view sets.
    pub definition: serde_json::Map<String, serde_json::Value>,
    /// The remaining fields, kept so `--output json` prints the response.
    #[serde(flatten)]
    pub rest: serde_json::Map<String, serde_json::Value>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ResolvedSavedQuery {
    #[serde(flatten)]
    pub query: SavedQuery,
    pub resolved_team_id: i64,
}

#[derive(Debug, Clone, Deserialize)]
pub struct SavedQueryContent {
    #[serde(default)]
    pub version: Option<i32>,
    #[serde(default, rename = "sourceId")]
    pub source_id: Option<i64>,
    #[serde(default, rename = "timeRange")]
    pub time_range: Option<CollectionTimeRange>,
    #[serde(default)]
    pub limit: Option<u32>,
    #[serde(default)]
    pub content: Option<String>,
    #[serde(default)]
    pub variables: Option<Vec<CollectionVariable>>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct CollectionTimeRange {
    #[serde(default)]
    pub relative: Option<String>,
    #[serde(default)]
    pub absolute: Option<CollectionAbsoluteTime>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct CollectionAbsoluteTime {
    pub start: i64,
    pub end: i64,
}

/// One persisted record of a query the caller executed against a source,
/// returned newest-first by `GET /api/v1/me/query-history`.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct QueryHistoryEntry {
    pub id: i64,
    #[serde(default)]
    pub user_id: Option<i64>,
    pub team_id: i64,
    pub source_id: i64,
    pub query_text: String,
    pub query_language: String,
    pub duration_ms: i64,
    pub row_count: i64,
    pub created_at: DateTime<Utc>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct CollectionVariable {
    pub name: String,
    #[serde(default, rename = "type")]
    pub var_type: Option<String>,
    #[serde(default)]
    pub label: Option<String>,
    #[serde(default, rename = "inputType")]
    pub input_type: Option<String>,
    #[serde(default)]
    pub value: Option<serde_json::Value>,
    #[serde(default, rename = "defaultValue")]
    pub default_value: Option<serde_json::Value>,
    #[serde(default)]
    pub options: Vec<serde_json::Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct TemplateVariable {
    pub name: String,
    #[serde(rename = "type")]
    pub var_type: String,
    pub value: serde_json::Value,
    #[serde(skip)]
    pub origin: &'static str,
}

impl SavedQueryContent {
    pub fn query_variables(
        &self,
        overrides: &[String],
    ) -> crate::error::Result<Vec<TemplateVariable>> {
        let saved = self.variables.as_deref().unwrap_or_default();
        if saved.is_empty() && !overrides.is_empty() {
            return Err(crate::error::Error::invalid_input(
                "This query has no variables; --var cannot be used",
            ));
        }
        let names = saved
            .iter()
            .map(|v| v.name.as_str())
            .collect::<Vec<_>>()
            .join(", ");
        let mut values: std::collections::HashMap<&str, Vec<serde_json::Value>> =
            std::collections::HashMap::new();
        for item in overrides {
            let (name, value) = item.split_once('=').ok_or_else(|| {
                crate::error::Error::invalid_input(format!(
                    "Invalid --var {item:?}, expected name=value. Saved variables: {names}"
                ))
            })?;
            if name.trim() != name || !saved.iter().any(|v| v.name == name) {
                return Err(crate::error::Error::invalid_input(format!(
                    "Invalid --var name {name:?}. Saved variables: {names}"
                )));
            }
            values
                .entry(name)
                .or_default()
                .push(serde_json::Value::String(value.to_string()));
        }
        saved
            .iter()
            .map(|variable| {
                let (value, origin) = if let Some(mut supplied) =
                    values.remove(variable.name.as_str())
                {
                    let multi = variable.input_type.as_deref() == Some("multiselect");
                    if supplied.len() > 1 && !multi {
                        return Err(crate::error::Error::invalid_input(format!(
                            "Repeated --var for {} requires a multiselect variable. Saved variables: {names}", variable.name
                        )));
                    }
                    (
                        if multi && supplied.len() == 1 && supplied[0] == serde_json::Value::String(String::new()) {
                            serde_json::Value::Array(Vec::new())
                        } else if supplied.len() == 1 {
                            supplied.remove(0)
                        } else {
                            serde_json::Value::Array(supplied)
                        },
                        "--var",
                    )
                } else if let Some(value) = variable.value.as_ref().filter(|v| {
                    !v.is_null()
                        && v.as_str() != Some("")
                        && v.as_array().is_none_or(|a| !a.is_empty())
                }) {
                    (value.clone(), "saved value")
                } else {
                    (
                        variable
                            .default_value
                            .clone()
                            .unwrap_or(serde_json::Value::Null),
                        if variable.default_value.as_ref().is_none_or(|v| v.is_null()) {
                            "unset"
                        } else {
                            "default"
                        },
                    )
                };
                Ok(TemplateVariable {
                    name: variable.name.clone(),
                    var_type: variable
                        .var_type
                        .clone()
                        .unwrap_or_else(|| "text".to_string()),
                    value,
                    origin,
                })
            })
            .collect()
    }
}

/// The server sends `execution_time_ms` as a JSON number that can carry a
/// fraction (Loki reports sub-millisecond durations). The CLI shows whole
/// milliseconds, so it rounds rather than rejecting the response.
fn whole_millis<'de, D: serde::Deserializer<'de>>(deserializer: D) -> Result<i64, D::Error> {
    Ok(f64::deserialize(deserializer)?.round() as i64)
}

#[cfg(test)]
mod source_tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn a_translation_reads_null_warnings_as_none() {
        let translation: TranslateResponse =
            serde_json::from_value(json!({"valid": true, "warnings": null})).unwrap();
        assert!(translation.warnings.is_empty());
    }

    #[test]
    fn loki_source_displays_its_backend_and_target() {
        let source: Source = serde_json::from_value(json!({
            "id": 1,
            "name": "Platform logs",
            "source_type": "loki",
            "connection": {"base_url": "http://loki:3100"}
        }))
        .unwrap();

        assert_eq!(source.source_type_label(), "Loki");
        assert_eq!(source.target_ref().as_deref(), Some("http://loki:3100"));
    }
}

#[cfg(test)]
mod template_request_tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn explicit_empty_override_on_multiselect_sends_empty_list() {
        let content: SavedQueryContent = serde_json::from_value(json!({
            "content": "svc IN ({{x}})",
            "variables": [{"name":"x", "inputType":"multiselect", "options":["a","b"], "defaultValue":["a"]}]
        }))
        .unwrap();
        assert_eq!(
            content.query_variables(&["x=".into()]).unwrap()[0].value,
            json!([])
        );
    }

    #[test]
    fn only_multiselect_accepts_repeated_overrides() {
        for expression in [
            "IN ({{x}})",
            "in({{x}})",
            "min({{x}})",
            "arrayJoin({{x}})",
            "{{x}}",
        ] {
            for (input, options) in [
                (None, json!([])),
                (None, json!(["a", "b"])),
                (Some("input"), json!([])),
                (Some("select"), json!(["a", "b"])),
                (Some("multiselect"), json!([])),
                (Some("multiselect"), json!(["a", "b"])),
            ] {
                let content: SavedQueryContent = serde_json::from_value(json!({
                    "content": expression,
                    "variables": [{"name":"x", "inputType":input, "options":options}]
                }))
                .unwrap();
                let result = content.query_variables(&["x=a".into(), "x=b".into()]);
                if input == Some("multiselect") {
                    assert_eq!(result.unwrap()[0].value, json!(["a", "b"]));
                } else {
                    let error = result.unwrap_err().to_string();
                    assert!(error.contains("multiselect"), "{error}");
                    assert!(error.contains("x"), "{error}");
                }
            }
        }
    }

    #[test]
    fn variables_without_defaults_have_unset_origin() {
        let content: SavedQueryContent = serde_json::from_value(json!({
            "variables":[{"name":"x"}]
        }))
        .unwrap();
        let variables = content.query_variables(&[]).unwrap();
        assert_eq!(variables[0].origin, "unset");
        assert!(variables[0].value.is_null());
    }

    #[test]
    fn overrides_on_queries_without_variables_explain_the_problem() {
        let empty: SavedQueryContent = serde_json::from_value(json!({})).unwrap();
        assert!(
            empty
                .query_variables(&["x=a".into()])
                .unwrap_err()
                .to_string()
                .contains("query has no variables")
        );
    }

    #[test]
    fn empty_saved_values_use_defaults_but_explicit_empty_clears() {
        for empty in [json!(""), json!(null), json!([])] {
            let content: SavedQueryContent = serde_json::from_value(json!({
                "content": "SELECT {{required}} [[WHERE env = {{env}}]]",
                "variables": [
                    {"name":"required","type":"number","defaultValue":42},
                    {"name":"env","type":"text","value":empty,"defaultValue":"prod"}
                ]
            }))
            .unwrap();
            let variables = content.query_variables(&[]).unwrap();
            assert_eq!(variables[0].value, json!(42));
            assert_eq!(variables[1].value, json!("prod"));
            assert_eq!(variables[1].origin, "default");
            let cleared = content.query_variables(&["env=".into()]).unwrap();
            assert_eq!(cleared[1].value, json!(""));
            assert_eq!(cleared[1].origin, "--var");
        }
    }

    #[test]
    fn saved_values_and_multiselect_overrides_retain_their_shape() {
        let content: SavedQueryContent = serde_json::from_value(json!({
            "content":"env IN ( {{env}} )",
            "variables":[{"name":"env","inputType":"multiselect","value":"saved","defaultValue":"default"}]
        }))
        .unwrap();
        assert_eq!(
            content.query_variables(&[]).unwrap()[0].origin,
            "saved value"
        );
        assert_eq!(
            content.query_variables(&[]).unwrap()[0].value,
            json!("saved")
        );
        assert_eq!(
            content.query_variables(&["env=a".into()]).unwrap()[0].value,
            json!("a")
        );
        assert_eq!(
            content
                .query_variables(&["env=a".into(), "env=b".into()])
                .unwrap()[0]
                .value,
            json!(["a", "b"])
        );
    }

    #[test]
    fn saved_variables_reach_both_request_dialects_without_rendering() {
        let query =
            "SELECT {{text}}, {{number}}, {{date}}, {{day}} [[WHERE service = {{optional}}]]";
        let content: SavedQueryContent = serde_json::from_value(json!({
            "content": query,
            "variables": [
                {"name": "text", "type": "text", "value": "O'Reilly"},
                {"name": "number", "type": "number", "value": 42},
                {"name": "date", "type": "date", "value": "2026-11-12 23:59:00"},
                {"name": "day", "type": "day", "value": "2026-11-12"},
                {"name": "optional", "type": "text", "value": null}
            ]
        }))
        .unwrap();
        let expected = json!([
            {"name": "text", "type": "text", "value": "O'Reilly"},
            {"name": "number", "type": "number", "value": 42},
            {"name": "date", "type": "date", "value": "2026-11-12 23:59:00"},
            {"name": "day", "type": "day", "value": "2026-11-12"},
            {"name": "optional", "type": "text", "value": null}
        ]);
        let native = SqlQueryRequest {
            interval: None,
            query_text: content.content.clone().unwrap(),
            variables: content.query_variables(&[]).unwrap(),
            limit: None,
            timezone: None,
            start_time: None,
            end_time: None,
            query_timeout: None,
        };
        let dsl = QueryRequest {
            query: content.content.clone().unwrap(),
            variables: content.query_variables(&[]).unwrap(),
            start_time: String::new(),
            end_time: String::new(),
            timezone: None,
            limit: None,
            query_timeout: None,
            interval: None,
        };
        let native = serde_json::to_value(native).unwrap();
        let dsl = serde_json::to_value(dsl).unwrap();
        assert_eq!(native["query_text"], query);
        assert_eq!(dsl["query"], query);
        assert_eq!(native["variables"], expected);
        assert_eq!(dsl["variables"], expected);
    }

    #[test]
    fn overrides_keep_saved_types_and_split_only_the_first_equals() {
        let content: SavedQueryContent = serde_json::from_value(json!({"variables": [
            {"name": "d", "type": "day", "value": "2026-11-12"},
            {"name": "n", "type": "number", "value": 1},
            {"name": "t", "value": "old"}
        ]}))
        .unwrap();
        let variables = content
            .query_variables(&["d=2026-11-13".into(), "n=2".into(), "t=a=b".into()])
            .unwrap();
        assert_eq!(
            serde_json::to_value(variables).unwrap(),
            json!([
                {"name": "d", "type": "day", "value": "2026-11-13"},
                {"name": "n", "type": "number", "value": "2"},
                {"name": "t", "type": "text", "value": "a=b"}
            ])
        );
    }
}

/// One audit event from `GET /api/v1/admin/audit-events`. Action, outcome,
/// auth method and target type stay strings: the server adds kinds without
/// a CLI release.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AuditEvent {
    pub id: String,
    pub occurred_at: DateTime<Utc>,
    pub action: String,
    pub outcome: String,
    pub reason: String,
    pub actor_type: String,
    pub actor_id: Option<i64>,
    pub actor_label: String,
    pub auth_method: String,
    pub credential_id: String,
    pub client_id: String,
    pub target_type: String,
    pub target_id: String,
    pub target_label: String,
    pub team_id: Option<i64>,
    pub source_id: Option<i64>,
    pub ip: String,
    pub user_agent: String,
    pub http_method: String,
    pub route: String,
    pub status: u16,
    pub changes: serde_json::Map<String, serde_json::Value>,
    pub detail: serde_json::Map<String, serde_json::Value>,
}

#[derive(Debug, Deserialize)]
pub(crate) struct AuditEventsPage {
    pub events: Vec<AuditEvent>,
    #[serde(default)]
    pub next_cursor: String,
}

/// Result of a paged audit event listing, preserving `next_cursor` for
/// output version 2's `{items, next_cursor}` envelope (`None` on the last page).
#[derive(Debug, Clone)]
pub struct AuditEventsResult {
    pub items: Vec<AuditEvent>,
    pub next_cursor: Option<String>,
}

/// Filters of the audit event list. `None` leaves a filter off; without
/// `from` the server starts seven days before `to`.
#[derive(Debug, Clone, Default)]
pub struct AuditEventFilter {
    pub team_id: Option<i64>,
    pub source_id: Option<i64>,
    pub auth_method: Option<String>,
    pub credential_id: Option<String>,
    pub order: Option<String>,
    pub from: Option<DateTime<Utc>>,
    pub to: Option<DateTime<Utc>>,
    /// An exact action, or a resource with a trailing dot such as `source.`.
    pub action: Option<String>,
    pub actor_id: Option<i64>,
    pub target_type: Option<String>,
    pub target_id: Option<String>,
    pub outcome: Option<String>,
}

/// The schema advisor's stored report of a ClickHouse source, as
/// `GET .../advisor` and its refresh return it. `report` is `None` before the
/// first analysis.
#[derive(Debug, Clone, Deserialize)]
pub struct SchemaAdvice {
    pub source_id: i64,
    pub generated_at: Option<DateTime<Utc>>,
    pub window_days: Option<u32>,
    pub stale: bool,
    pub report: Option<SchemaAdvisorReport>,
    #[serde(default)]
    pub dismissals: Vec<SchemaFindingDismissal>,
}

/// Statuses and impacts stay strings: the server adds kinds without a CLI
/// release.
#[derive(Debug, Clone, Deserialize)]
pub struct SchemaAdvisorReport {
    pub status: String,
    #[serde(default)]
    pub reason: String,
    #[serde(default)]
    pub clickhouse_version: String,
    pub target: Option<SchemaAdvisorTarget>,
    #[serde(default)]
    pub inputs: Vec<SchemaAdvisorInput>,
    pub queries_analyzed: i64,
    pub queries_unanalyzed: i64,
    #[serde(default)]
    pub findings: Vec<SchemaFinding>,
    #[serde(default)]
    pub notes: Vec<String>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct SchemaAdvisorTarget {
    pub kind: String,
    pub database: String,
    pub table: String,
    #[serde(default)]
    pub cluster: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct SchemaAdvisorInput {
    pub name: String,
    pub state: String,
    #[serde(default)]
    pub detail: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct SchemaFinding {
    pub id: String,
    pub rule: String,
    pub impact: String,
    pub title: String,
    #[serde(default)]
    pub evidence: Vec<SchemaFindingEvidence>,
    /// Statements in the order to run them; empty when `rebuild` is set.
    #[serde(default)]
    pub ddl: Vec<String>,
    #[serde(default)]
    pub rebuild: bool,
    #[serde(default)]
    pub candidate: bool,
    #[serde(default)]
    pub gain: String,
    #[serde(default)]
    pub cost: String,
    #[serde(default)]
    pub verify: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct SchemaFindingEvidence {
    pub label: String,
    pub value: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct SchemaFindingDismissal {
    pub finding_id: String,
    #[serde(default)]
    pub reason: String,
}
