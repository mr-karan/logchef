use serde_json::Value;

use super::{ApiResponse, Client, Data, SavedView, SavedViewList};
use crate::Result;

fn views(team: i64, source: i64) -> String {
    format!("/api/v1/teams/{team}/sources/{source}/views")
}

impl Client {
    pub async fn list_saved_views(&self, team: i64, source: i64) -> Result<Data<SavedViewList>> {
        let response: ApiResponse<Value> = self.get(&views(team, source)).await?;
        Ok(Data::new(response.data))
    }

    pub async fn get_saved_view(&self, team: i64, source: i64, id: i64) -> Result<Data<SavedView>> {
        let response: ApiResponse<Value> =
            self.get(&format!("{}/{id}", views(team, source))).await?;
        Ok(Data::new(response.data))
    }

    pub async fn create_saved_view(
        &self,
        team: i64,
        source: i64,
        body: &Value,
    ) -> Result<Data<SavedView>> {
        let response: ApiResponse<Value> = self.post(&views(team, source), body).await?;
        Ok(Data::new(response.data))
    }

    pub async fn update_saved_view(
        &self,
        team: i64,
        source: i64,
        id: i64,
        body: &Value,
    ) -> Result<Data<SavedView>> {
        let response: ApiResponse<Value> = self
            .put(&format!("{}/{id}", views(team, source)), body)
            .await?;
        Ok(Data::new(response.data))
    }

    pub async fn delete_saved_view(&self, team: i64, source: i64, id: i64) -> Result<Value> {
        let response: ApiResponse<Value> = self
            .delete(&format!("{}/{id}", views(team, source)))
            .await?;
        Ok(response.data)
    }

    pub async fn set_saved_view_default(
        &self,
        team: i64,
        source: i64,
        id: i64,
        enabled: bool,
    ) -> Result<Data<SavedView>> {
        let path = format!("{}/{id}/default", views(team, source));
        let response: ApiResponse<Value> = if enabled {
            let url = format!("{}{path}", self.base_url);
            let response = self.send(|| self.http.put(&url)).await?;
            self.handle_response(response).await?
        } else {
            self.delete(&path).await?
        };
        Ok(Data::new(response.data))
    }
}
