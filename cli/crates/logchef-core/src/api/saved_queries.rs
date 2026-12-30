use super::{ApiResponse, Client, Data, ResolvedSavedQuery, SavedQuery};
use crate::error::Result;
use serde_json::Value;

impl Client {
    pub async fn list_saved_queries(&self, source_id: Option<i64>) -> Result<Vec<SavedQuery>> {
        let path = match source_id {
            Some(source_id) => format!("/api/v1/saved-queries?source_id={}", source_id),
            None => "/api/v1/saved-queries".to_string(),
        };
        let response: ApiResponse<Vec<SavedQuery>> = self.get(&path).await?;
        Ok(response.data)
    }

    pub async fn resolve_saved_query(
        &self,
        query_id: i64,
        team_id: Option<i64>,
    ) -> Result<ResolvedSavedQuery> {
        let path = match team_id {
            Some(team_id) => format!(
                "/api/v1/saved-queries/{}/resolve?team_id={}",
                query_id, team_id
            ),
            None => format!("/api/v1/saved-queries/{}/resolve", query_id),
        };
        let response: ApiResponse<ResolvedSavedQuery> = self.get(&path).await?;
        Ok(response.data)
    }

    pub async fn get_saved_query(&self, id: i64) -> Result<Data<SavedQuery>> {
        let response: ApiResponse<Value> = self.get(&format!("/api/v1/saved-queries/{id}")).await?;
        Ok(Data::new(response.data))
    }

    pub async fn create_saved_query(&self, body: &Value) -> Result<Data<SavedQuery>> {
        let response: ApiResponse<Value> = self.post("/api/v1/saved-queries", body).await?;
        Ok(Data::new(response.data))
    }

    pub async fn update_saved_query(&self, id: i64, body: &Value) -> Result<Data<SavedQuery>> {
        let response: ApiResponse<Value> = self
            .put(&format!("/api/v1/saved-queries/{id}"), body)
            .await?;
        Ok(Data::new(response.data))
    }

    pub async fn delete_saved_query(&self, id: i64) -> Result<Value> {
        let response: ApiResponse<Value> =
            self.delete(&format!("/api/v1/saved-queries/{id}")).await?;
        Ok(response.data)
    }
}
