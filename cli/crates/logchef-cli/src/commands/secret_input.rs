use super::documents::Input;
use anyhow::Result;
use clap::Args;
use logchef_core::Error;
use serde_json::Value;
use std::{io::Read, path::PathBuf};

#[derive(Args)]
pub(super) struct SecretInput {
    #[command(flatten)]
    input: Input,
    /// Read the credential from a file, without its final line ending
    #[arg(long, conflicts_with = "secret_stdin")]
    secret_file: Option<PathBuf>,
    /// Read the credential on stdin. Supply the JSON request with --file
    #[arg(long)]
    secret_stdin: bool,
}

impl SecretInput {
    pub fn read(&self, kind: &str, keys: &[&str]) -> Result<(Value, Option<String>)> {
        if self.secret_stdin && self.input.file == "-" {
            return Err(Error::invalid_input("Use --file with --secret-stdin").into());
        }
        let body = self.input.read(kind, keys).map_err(|_| {
            Error::invalid_input(format!(
                "Expected a readable {kind} JSON object with fields: {}",
                keys.join(", ")
            ))
        })?;
        let mut secret = String::new();
        if let Some(file) = &self.secret_file {
            secret = std::fs::read_to_string(file)
                .map_err(|_| Error::invalid_input("Cannot read --secret-file"))?;
        } else if self.secret_stdin {
            std::io::stdin()
                .read_to_string(&mut secret)
                .map_err(|_| Error::invalid_input("Cannot read the credential on stdin"))?;
        } else {
            return Ok((body, None));
        }
        if secret.ends_with('\n') {
            secret.pop();
            if secret.ends_with('\r') {
                secret.pop();
            }
        }
        Ok((body, Some(secret)))
    }
}

pub(super) fn insert_secret(slot: &mut Value, secret: String) -> Result<()> {
    if !slot.is_null() && slot != "" {
        return Err(Error::invalid_input("Supply the credential only once").into());
    }
    *slot = secret.into();
    Ok(())
}
