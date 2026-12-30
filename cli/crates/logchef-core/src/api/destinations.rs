use super::{Client, Data, Destination, sensitive::sanitized};
use crate::Result;
use serde_json::Value;

const PATH: &str = "/api/v1/notification-destinations";
impl Client {
    pub async fn list_destinations(&self) -> Result<Data<Vec<Destination>>> {
        sanitized(self.get_data(PATH).await, &Value::Null)
    }
    pub async fn create_destination(&self, body: &Value) -> Result<Data<Value>> {
        sanitized(self.post_data(PATH, body).await, body)
    }
    pub async fn update_destination(&self, id: i64, body: &Value) -> Result<Data<Value>> {
        sanitized(self.put_data(&format!("{PATH}/{id}"), body).await, body)
    }
    pub async fn test_destination(&self, body: &Value) -> Result<Data<Value>> {
        sanitized(self.post_data(&format!("{PATH}/test"), body).await, body)
    }
    pub async fn delete_destination(&self, id: i64) -> Result<Value> {
        self.delete_document(&format!("{PATH}/{id}")).await
    }
}
