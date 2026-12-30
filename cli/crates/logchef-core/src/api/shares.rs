use chrono::{DateTime, Utc};
use serde::Deserialize;
use serde_json::Value;

use super::{ApiResponse, Client, Data};
use crate::{Error, Result};

#[derive(Deserialize)]
pub struct QueryShare {
    pub token: String,
    pub share_url: Option<String>,
    pub source_id: i64,
    pub expires_at: DateTime<Utc>,
}

fn path(token: &str) -> Result<String> {
    // The server generates unpadded URL-safe base64 tokens.
    if token.is_empty()
        || !token
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_'))
    {
        return Err(Error::invalid_input(
            "Expected a share token, without the URL",
        ));
    }
    Ok(format!("/api/v1/query-shares/{token}"))
}

impl Client {
    pub async fn create_query_share(
        &self,
        team: i64,
        source: i64,
        body: &Value,
    ) -> Result<Data<QueryShare>> {
        let response: ApiResponse<Value> = self
            .post(
                &format!("/api/v1/teams/{team}/sources/{source}/query-shares"),
                body,
            )
            .await?;
        Ok(Data::new(response.data))
    }

    pub async fn get_query_share(&self, token: &str) -> Result<Data<QueryShare>> {
        let response: ApiResponse<Value> = self.get(&path(token)?).await?;
        Ok(Data::new(response.data))
    }

    pub async fn delete_query_share(&self, token: &str) -> Result<Value> {
        self.delete_document(&path(token)?).await
    }
    pub(super) async fn delete_document(&self, path: &str) -> Result<Value> {
        let url = format!("{}{path}", self.base_url);
        let response = self.send(|| self.http.delete(&url)).await?;
        if response.status() == reqwest::StatusCode::NO_CONTENT {
            return Ok(Value::Null);
        }
        let response: ApiResponse<Value> = self.handle_response(response).await?;
        Ok(response.data)
    }
}
