use super::{Client, Data, User};
use crate::{Error, Result};
use serde_json::Value;

fn segment(s: &str) -> Result<String> {
    if matches!(s, "" | "." | "..") || s.contains('/') {
        return Err(Error::invalid_input("Expected a setting key or category"));
    }
    Ok(urlencoding::encode(s).into_owned())
}

impl Client {
    pub async fn list_users(&self, admin: bool) -> Result<Data<Vec<User>>> {
        self.get_data(if admin {
            "/api/v1/admin/users"
        } else {
            "/api/v1/users"
        })
        .await
    }
    pub async fn get_user(&self, id: i64) -> Result<Data<Value>> {
        self.get_data(&format!("/api/v1/admin/users/{id}")).await
    }
    pub async fn list_tokens(&self) -> Result<Data<Value>> {
        self.get_data("/api/v1/me/tokens").await
    }
    pub async fn service_accounts(&self) -> Result<Data<Vec<User>>> {
        self.get_data("/api/v1/admin/service-accounts").await
    }
    pub async fn service_tokens(&self, id: i64) -> Result<Data<Value>> {
        self.get_data(&format!("/api/v1/admin/service-accounts/{id}/tokens"))
            .await
    }
    pub async fn service_teams(&self, id: i64) -> Result<Data<Value>> {
        self.get_data(&format!("/api/v1/admin/service-accounts/{id}/teams"))
            .await
    }
    pub async fn settings(&self, category: Option<&str>) -> Result<Data<Value>> {
        match category {
            None => self.get_data("/api/v1/admin/settings").await,
            Some(cat) => {
                self.get_data(&format!(
                    "/api/v1/admin/settings/category/{}",
                    segment(cat)?
                ))
                .await
            }
        }
    }
    pub async fn setting(&self, key: &str) -> Result<Data<Value>> {
        self.get_data(&format!("/api/v1/admin/settings/{}", segment(key)?))
            .await
    }
    pub async fn query_activity(
        &self,
        days: Option<u32>,
        account: Option<&str>,
        source: Option<i64>,
        user: Option<i64>,
    ) -> Result<Data<Value>> {
        let mut params = url::form_urlencoded::Serializer::new(String::new());
        for (key, value) in [
            ("days", days.map(|v| v.to_string())),
            ("account", account.map(str::to_string)),
            ("source_id", source.map(|v| v.to_string())),
            ("user_id", user.map(|v| v.to_string())),
        ] {
            if let Some(value) = value {
                params.append_pair(key, &value);
            }
        }
        let mut path = "/api/v1/admin/query-stats".to_owned();
        let query = params.finish();
        if !query.is_empty() {
            path.push('?');
            path.push_str(&query);
        }
        self.get_data(&path).await
    }
    pub async fn admin_saved_queries(&self) -> Result<Data<Value>> {
        self.get_data("/api/v1/admin/saved-queries").await
    }
    pub async fn collection_links_report(&self) -> Result<Data<Value>> {
        self.get_data("/api/v1/admin/collection-links/report").await
    }
}
