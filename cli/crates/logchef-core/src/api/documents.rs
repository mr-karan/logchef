use super::{ApiResponse, Client};
use crate::{Error, Result};
use serde::de::DeserializeOwned;
use serde_json::Value;
use std::marker::PhantomData;

/// A response's `data` as the server sent it. Only `parse` reads it into the
/// model, so `--output json` prints a field the model misreads unchanged.
#[derive(Debug)]
pub struct Data<T> {
    pub raw: Value,
    model: PhantomData<fn() -> T>,
}

impl<T: DeserializeOwned> Data<T> {
    pub(super) fn new(raw: Value) -> Self {
        Self {
            raw,
            model: PhantomData,
        }
    }

    pub fn parse(&self) -> Result<T> {
        serde_json::from_value(self.raw.clone()).map_err(|e| {
            Error::other(format!(
                "Failed to parse response: {e} (data: {})",
                self.raw
            ))
        })
    }
}

impl Client {
    pub(super) async fn get_data<T: DeserializeOwned>(&self, path: &str) -> Result<Data<T>> {
        let response: ApiResponse<Value> = self.get(path).await?;
        Ok(Data::new(response.data))
    }

    pub(super) async fn post_data<T: DeserializeOwned>(
        &self,
        path: &str,
        body: &Value,
    ) -> Result<Data<T>> {
        let response: ApiResponse<Value> = self.post(path, body).await?;
        Ok(Data::new(response.data))
    }

    pub(super) async fn put_data<T: DeserializeOwned>(
        &self,
        path: &str,
        body: &Value,
    ) -> Result<Data<T>> {
        let response: ApiResponse<Value> = self.put(path, body).await?;
        Ok(Data::new(response.data))
    }

    pub(super) async fn delete_data<T: DeserializeOwned>(&self, path: &str) -> Result<Data<T>> {
        let response: ApiResponse<Value> = self.delete(path).await?;
        Ok(Data::new(response.data))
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
