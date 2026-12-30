use chrono::{DateTime, Utc};
use serde::Deserialize;

use super::{ApiResponse, Client, Data, null_as_default};
use crate::error::Result;

use reqwest::Method;
use serde::de::DeserializeOwned;
use serde_json::Value;

// Keep this in sync with the schema 2 features we can round-trip. Never
// advertise a feature just because the server returned it in a document.
pub const DASHBOARD_FEATURES: &str = "result_frames,formats,result_charts,stat_compare,thresholds,table_rules,column_formats,tabs,free_grid,panel_time,loki_queries";

#[derive(Debug, Deserialize)]
pub struct Dashboard {
    pub id: i64,
    pub name: String,
    pub revision: i64,
}

/// One summary from `GET /api/v1/dashboards`. It carries no panels.
#[derive(Debug, Deserialize)]
pub struct DashboardSummary {
    pub id: i64,
    pub name: String,
    pub panel_count: i64,
    #[serde(default, deserialize_with = "null_as_default")]
    pub panel_types: Vec<String>,
    pub tab_count: i64,
    pub can_edit: bool,
    #[serde(default)]
    pub corrupt: bool,
    pub updated_at: DateTime<Utc>,
}

impl Client {
    async fn dashboard_request<T: DeserializeOwned>(
        &self,
        method: Method,
        id: Option<i64>,
        body: Option<&Value>,
    ) -> Result<Data<T>> {
        let mut url = format!("{}/api/v1/dashboards", self.base_url);
        if let Some(id) = id {
            url.push_str(&format!("/{id}"));
        }
        let response = self
            .send(|| {
                let request = self
                    .http
                    .request(method.clone(), &url)
                    .header("X-Logchef-Dashboard-Schema", "2")
                    .header("X-Logchef-Dashboard-Features", DASHBOARD_FEATURES);
                match body {
                    Some(value) => request.json(value),
                    None => request,
                }
            })
            .await?;
        let response: ApiResponse<Value> = self.handle_response(response).await?;
        Ok(Data::new(response.data))
    }

    pub async fn list_dashboards(&self) -> Result<Data<Vec<DashboardSummary>>> {
        self.dashboard_request(Method::GET, None, None).await
    }
    pub async fn get_dashboard(&self, id: i64) -> Result<Data<Dashboard>> {
        self.dashboard_request(Method::GET, Some(id), None).await
    }
    pub async fn create_dashboard(&self, body: &Value) -> Result<Data<Dashboard>> {
        self.dashboard_request(Method::POST, None, Some(body)).await
    }
    pub async fn update_dashboard(&self, id: i64, body: &Value) -> Result<Data<Dashboard>> {
        self.dashboard_request(Method::PUT, Some(id), Some(body))
            .await
    }
    pub async fn delete_dashboard(&self, id: i64) -> Result<Value> {
        Ok(self
            .dashboard_request::<Value>(Method::DELETE, Some(id), None)
            .await?
            .raw)
    }
}
