use super::{Client, Data};
use crate::Result;
use serde_json::Value;

impl Client {
    pub async fn export_provisioning(&self) -> Result<Data<Value>> {
        self.get_data("/api/v1/admin/provisioning/export").await
    }
}
