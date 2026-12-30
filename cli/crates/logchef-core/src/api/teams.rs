use super::{Client, Data, Team};
use crate::Result;
use serde_json::{Value, json};

impl Client {
    pub async fn admin_teams(&self) -> Result<Data<Vec<Team>>> {
        self.get_data("/api/v1/admin/teams").await
    }
    pub async fn team_memberships(&self) -> Result<Data<Value>> {
        self.get_data("/api/v1/admin/team-memberships").await
    }
    pub async fn get_team(&self, id: i64) -> Result<Data<Value>> {
        self.get_data(&format!("/api/v1/teams/{id}")).await
    }
    pub async fn create_team(&self, body: &Value) -> Result<Data<Value>> {
        self.post_data("/api/v1/admin/teams", body).await
    }
    pub async fn update_team(&self, id: i64, body: &Value) -> Result<Data<Value>> {
        self.put_data(&format!("/api/v1/teams/{id}"), body).await
    }
    pub async fn delete_team(&self, id: i64) -> Result<Value> {
        self.delete_document(&format!("/api/v1/admin/teams/{id}"))
            .await
    }
    pub async fn team_members(&self, id: i64) -> Result<Data<Value>> {
        self.get_data(&format!("/api/v1/teams/{id}/members")).await
    }
    pub async fn add_team_member(&self, id: i64, body: &Value) -> Result<Data<Value>> {
        self.post_data(&format!("/api/v1/teams/{id}/members"), body)
            .await
    }
    pub async fn update_team_member(
        &self,
        id: i64,
        user: i64,
        body: &Value,
    ) -> Result<Data<Value>> {
        self.put_data(&format!("/api/v1/teams/{id}/members/{user}"), body)
            .await
    }
    pub async fn remove_team_member(&self, id: i64, user: i64) -> Result<Value> {
        self.delete_document(&format!("/api/v1/teams/{id}/members/{user}"))
            .await
    }
    pub async fn link_team_source(&self, id: i64, source: i64) -> Result<Data<Value>> {
        self.post_data(
            &format!("/api/v1/teams/{id}/sources"),
            &json!({"source_id":source}),
        )
        .await
    }
    pub async fn unlink_team_source(&self, id: i64, source: i64) -> Result<Value> {
        self.delete_document(&format!("/api/v1/teams/{id}/sources/{source}"))
            .await
    }
}
