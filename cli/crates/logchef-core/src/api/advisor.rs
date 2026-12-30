use super::{Client, Data};
use crate::{Error, Result};
use serde_json::{Value, json};

fn dismissal(id: i64, finding: &str) -> Result<String> {
    if matches!(finding, "" | "." | "..") || finding.contains('/') {
        return Err(Error::invalid_input("Expected a finding ID"));
    }
    Ok(format!(
        "/api/v1/admin/sources/{id}/advisor/findings/{}/dismissal",
        urlencoding::encode(finding)
    ))
}

impl Client {
    pub async fn schedule_advice(&self, id: i64, enabled: bool) -> Result<Data<Value>> {
        self.put_data(
            &format!("/api/v1/admin/sources/{id}/advisor/schedule"),
            &json!({"enabled":enabled}),
        )
        .await
    }
    pub async fn dismiss_finding(
        &self,
        id: i64,
        finding: &str,
        reason: &str,
    ) -> Result<Data<Value>> {
        self.put_data(&dismissal(id, finding)?, &json!({"reason":reason}))
            .await
    }
    pub async fn restore_finding(&self, id: i64, finding: &str) -> Result<Value> {
        self.delete_document(&dismissal(id, finding)?).await
    }
}
