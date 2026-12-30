use serde::Deserialize;
use serde_json::Value;

use super::{ApiResponse, Client, Data};
use crate::Result;

#[derive(Deserialize)]
pub struct Collection {
    pub id: i64,
    pub name: String,
    pub caller_role: String,
    pub item_count: i64,
}

#[derive(Deserialize)]
pub struct CollectionItem {
    pub query: ItemQuery,
    pub kind: String,
    pub runnable: bool,
}

#[derive(Deserialize)]
pub struct ItemQuery {
    pub id: i64,
    pub name: String,
}

#[derive(Deserialize)]
pub struct CollectionLink {
    pub collection_id: i64,
    pub saved_query_id: i64,
    pub kind: String,
}

#[derive(Deserialize)]
pub struct CollectionMember {
    pub user_id: i64,
    pub role: String,
    #[serde(default)]
    pub email: String,
}

#[derive(Deserialize)]
pub struct CollectionTeam {
    pub team_id: i64,
    pub team_name: String,
}

#[derive(Deserialize)]
pub struct CollectionMessage {
    pub message: String,
}

const COLLECTIONS: &str = "/api/v1/collections";

impl Client {
    pub async fn list_collections(&self) -> Result<Data<Vec<Collection>>> {
        let response: ApiResponse<Value> = self.get(COLLECTIONS).await?;
        Ok(Data::new(response.data))
    }
    pub async fn get_collection(&self, id: i64) -> Result<Data<Collection>> {
        let response: ApiResponse<Value> = self.get(&format!("{COLLECTIONS}/{id}")).await?;
        Ok(Data::new(response.data))
    }
    pub async fn create_collection(&self, body: &Value) -> Result<Data<Collection>> {
        let response: ApiResponse<Value> = self.post(COLLECTIONS, body).await?;
        Ok(Data::new(response.data))
    }
    pub async fn update_collection(&self, id: i64, body: &Value) -> Result<Data<Collection>> {
        let response: ApiResponse<Value> = self.put(&format!("{COLLECTIONS}/{id}"), body).await?;
        Ok(Data::new(response.data))
    }
    pub async fn delete_collection(&self, id: i64) -> Result<Value> {
        let response: ApiResponse<Value> = self.delete(&format!("{COLLECTIONS}/{id}")).await?;
        Ok(response.data)
    }
    pub async fn list_collection_items(&self, id: i64) -> Result<Data<Vec<CollectionItem>>> {
        let response: ApiResponse<Value> = self.get(&format!("{COLLECTIONS}/{id}/items")).await?;
        Ok(Data::new(response.data))
    }
    pub async fn add_collection_item(
        &self,
        id: i64,
        body: &Value,
    ) -> Result<(Data<CollectionLink>, bool)> {
        // The server returns the same link on a repeated pin, with 200 instead of 201.
        let url = format!("{}{COLLECTIONS}/{id}/items", self.base_url);
        let response = self.send(|| self.http.post(&url).json(body)).await?;
        let created = response.status() == reqwest::StatusCode::CREATED;
        let response: ApiResponse<Value> = self.handle_response(response).await?;
        Ok((Data::new(response.data), created))
    }
    pub async fn update_collection_item(
        &self,
        id: i64,
        query: i64,
        body: &Value,
    ) -> Result<Data<CollectionLink>> {
        let response: ApiResponse<Value> = self
            .put(&format!("{COLLECTIONS}/{id}/items/{query}"), body)
            .await?;
        Ok(Data::new(response.data))
    }
    pub async fn remove_collection_item(&self, id: i64, query: i64) -> Result<Value> {
        let response: ApiResponse<Value> = self
            .delete(&format!("{COLLECTIONS}/{id}/items/{query}"))
            .await?;
        Ok(response.data)
    }
    pub async fn list_collection_members(&self, id: i64) -> Result<Data<Vec<CollectionMember>>> {
        let response: ApiResponse<Value> = self.get(&format!("{COLLECTIONS}/{id}/members")).await?;
        Ok(Data::new(response.data))
    }
    pub async fn add_collection_member(
        &self,
        id: i64,
        body: &Value,
    ) -> Result<Data<CollectionMessage>> {
        let response: ApiResponse<Value> = self
            .post(&format!("{COLLECTIONS}/{id}/members"), body)
            .await?;
        Ok(Data::new(response.data))
    }
    pub async fn update_collection_member(
        &self,
        id: i64,
        user: i64,
        body: &Value,
    ) -> Result<Data<CollectionMessage>> {
        let response: ApiResponse<Value> = self
            .put(&format!("{COLLECTIONS}/{id}/members/{user}"), body)
            .await?;
        Ok(Data::new(response.data))
    }
    pub async fn remove_collection_member(&self, id: i64, user: i64) -> Result<Value> {
        let response: ApiResponse<Value> = self
            .delete(&format!("{COLLECTIONS}/{id}/members/{user}"))
            .await?;
        Ok(response.data)
    }
    pub async fn list_collection_teams(&self, id: i64) -> Result<Data<Vec<CollectionTeam>>> {
        let response: ApiResponse<Value> = self.get(&format!("{COLLECTIONS}/{id}/teams")).await?;
        Ok(Data::new(response.data))
    }
    pub async fn add_collection_team(
        &self,
        id: i64,
        body: &Value,
    ) -> Result<Data<CollectionMessage>> {
        let response: ApiResponse<Value> = self
            .post(&format!("{COLLECTIONS}/{id}/teams"), body)
            .await?;
        Ok(Data::new(response.data))
    }
    pub async fn remove_collection_team(&self, id: i64, team: i64) -> Result<Value> {
        let response: ApiResponse<Value> = self
            .delete(&format!("{COLLECTIONS}/{id}/teams/{team}"))
            .await?;
        Ok(response.data)
    }
}
