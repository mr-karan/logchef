use super::{AuditEventFilter, Client, audit_query};
use crate::Result;

impl Client {
    pub async fn export_audit_events(
        &self,
        filter: &AuditEventFilter,
    ) -> Result<reqwest::Response> {
        let mut url = format!("{}/api/v1/admin/audit-events/export", self.base_url);
        let query = audit_query(filter, None, "");
        if !query.is_empty() {
            url.push('?');
            url.push_str(&query);
        }
        let response = self.send(|| self.http.get(&url)).await?;
        if !response.status().is_success() {
            return Err(self.error_from(response).await);
        }
        Ok(response)
    }
}
