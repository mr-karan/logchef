use anyhow::Result;
use clap::Args;
use logchef_core::Error;
use logchef_core::api::Data;
use logchef_core::cache::{Identifier, parse_identifier_with_mode, resolve_unique_name};
use logchef_core::config::ContextAuth;
use serde::de::DeserializeOwned;
use serde_json::Value;

use super::{IdentifierFlags, changes_to_json, confirm_delete, diff_json_fields, read_json_object};
use crate::cli::{GlobalArgs, OutputVersion};
use crate::session::AuthedSession;
use crate::ui::{WriteAction, WriteEnvelope, print_write};

#[derive(Args)]
pub(super) struct Target {
    /// ID or exact name
    #[arg(value_name = "ID_OR_NAME")]
    pub value: String,
    #[command(flatten)]
    pub flags: IdentifierFlags,
}

impl Target {
    pub async fn resolve<T>(
        &self,
        kind: &str,
        list: impl Future<Output = logchef_core::error::Result<Vec<T>>>,
        fields: impl Fn(&T) -> (i64, &str),
    ) -> Result<i64> {
        match parse_identifier_with_mode(&self.value, self.flags.mode())? {
            Identifier::Id(id) => Ok(id),
            Identifier::Name(name) => {
                let items = list.await?;
                let matches: Vec<_> = items.iter().filter(|v| fields(v).1 == name).collect();
                Ok(resolve_unique_name(
                    kind,
                    &name,
                    &matches,
                    |v| fields(v).0,
                    |v| fields(v).1.to_owned(),
                )?)
            }
        }
    }
}

#[derive(Args)]
pub(super) struct Input {
    /// Request JSON file. Read stdin by default or with -f -
    #[arg(long, short = 'f', default_value = "-")]
    pub(super) file: String,
}

impl Input {
    pub fn read(&self, kind: &str, keys: &[&str]) -> Result<Value> {
        let body = read_json_object(&self.file, kind)?;
        for key in body.as_object().unwrap().keys() {
            if !keys.contains(&key.as_str()) {
                return Err(Error::invalid_input(format!(
                    "Unknown {kind} field '{key}'. Expected {}",
                    keys.join(", ")
                ))
                .into());
            }
        }
        Ok(body)
    }
}

pub(super) fn document_session(
    config: &logchef_core::Config,
    global: &GlobalArgs,
    write_scope: Option<&str>,
) -> Result<AuthedSession> {
    let session = crate::session::authed(config, global);
    let Some(scope) = write_scope else {
        return session;
    };
    let reason = || {
        format!(
            "This write requires an API token with {scope}. OAuth sign-in can only write alerts."
        )
    };
    let fix = "Pass --token or set LOGCHEF_AUTH_TOKEN";
    match session {
        Err(err)
            if matches!(
                err.downcast_ref::<Error>(),
                Some(Error::AuthRequired { .. })
            ) =>
        {
            Err(Error::AuthRequired {
                reason: reason(),
                fix: fix.to_owned(),
            }
            .into())
        }
        Ok(s) if global.token.is_none() && matches!(s.ctx.auth, Some(ContextAuth::OAuth(_))) => {
            Err(Error::api_with_type(
                None,
                format!("{} {fix}.", reason()),
                Some(logchef_core::error::INSUFFICIENT_SCOPE.into()),
            )
            .into())
        }
        other => other,
    }
}

#[derive(Args)]
pub(super) struct DeleteArgs {
    /// Confirm deletion without prompting (required in scripts)
    #[arg(long, short = 'y')]
    yes: bool,
    /// Succeed if the object is already absent
    #[arg(long)]
    if_exists: bool,
}

impl DeleteArgs {
    pub async fn run(
        &self,
        subject: &str,
        request: impl Future<Output = logchef_core::error::Result<Value>>,
        output: Output,
        version: OutputVersion,
    ) -> Result<()> {
        confirm_delete(self.yes, subject, &format!("Delete {subject}? [y/N] "))?;
        let (action, data) = match request.await {
            Ok(data) => (WriteAction::Deleted, data),
            Err(Error::Api {
                status: Some(404), ..
            }) if self.if_exists => (WriteAction::Unchanged, Value::Null),
            Err(e) => return Err(e.into()),
        };
        match output {
            Output::Text => println!("{action:?} {subject}."),
            Output::Json => print_write(
                version,
                data.clone(),
                WriteEnvelope::new(action, false, data),
            )?,
        }
        Ok(())
    }
}

#[derive(Clone, Copy, clap::ValueEnum, PartialEq)]
pub(super) enum Output {
    Text,
    Json,
}

impl Output {
    pub fn value(self, data: Data<Value>) -> Result<()> {
        self.show(data, |v| println!("{v:#}"))
    }
    pub fn mutation(
        self,
        version: OutputVersion,
        action: WriteAction,
        data: Data<Value>,
        before: Option<Value>,
        keys: &[&str],
    ) -> Result<()> {
        self.write(version, action, data, before, keys, |v| println!("{v:#}"))
    }

    pub fn show<T: DeserializeOwned>(self, data: Data<T>, text: impl FnOnce(T)) -> Result<()> {
        match self {
            Self::Text => text(data.parse()?),
            Self::Json => println!("{}", serde_json::to_string_pretty(&data.raw)?),
        }
        Ok(())
    }

    pub async fn before_item<T>(
        self,
        version: OutputVersion,
        list: impl Future<Output = logchef_core::Result<Data<Vec<T>>>>,
        id: i64,
    ) -> Result<Option<Value>> {
        Ok(self
            .before(version, list)
            .await?
            .and_then(|data| data.as_array()?.iter().find(|row| row["id"] == id).cloned()))
    }

    pub async fn before<T>(
        self,
        version: OutputVersion,
        get: impl Future<Output = logchef_core::error::Result<Data<T>>>,
    ) -> Result<Option<Value>> {
        if self == Self::Json && version.is_v2() {
            return Ok(Some(get.await?.raw));
        }
        Ok(None)
    }

    pub fn write<T: DeserializeOwned>(
        self,
        version: OutputVersion,
        action: WriteAction,
        data: Data<T>,
        before: Option<Value>,
        keys: &[&str],
        text: impl FnOnce(T),
    ) -> Result<()> {
        if self == Self::Text {
            let parsed = data.parse()?;
            print!("{action:?} ");
            text(parsed);
            return Ok(());
        }
        let changes = before.map(|old| changes_to_json(&diff_json_fields(&old, &data.raw, keys)));
        let envelope = WriteEnvelope::new(action, false, data.raw.clone()).with_changes(changes);
        print_write(version, data.raw, envelope)
    }
}

#[derive(Args)]
pub(super) struct SourceArgs {
    /// Team ID or name
    #[arg(long, short = 't', global = true)]
    team: Option<String>,
    /// Source ID or name
    #[arg(long, short = 'S', global = true)]
    source: Option<String>,
}

impl SourceArgs {
    pub async fn resolve(self, s: &AuthedSession, version: OutputVersion) -> Result<(i64, i64)> {
        let mut cache = logchef_core::Cache::new(&s.ctx.server_url);
        let team = self.team.or_else(|| s.ctx.defaults.team_with_env());
        let source = self.source.or_else(|| s.ctx.defaults.source_with_env());
        let team_id = super::resolve_team(&s.client, &mut cache, team, version).await?;
        let source_id =
            super::resolve_source(&s.client, &mut cache, team_id, source, version).await?;
        Ok((team_id, source_id))
    }
}

#[derive(Args)]
pub(super) struct RevisionInput {
    #[command(flatten)]
    input: Input,
    /// Require this revision when saving. Overrides the document's revision.
    #[arg(long)]
    if_revision: Option<i64>,
}

impl RevisionInput {
    pub fn read(&self, kind: &str, keys: &[&str]) -> Result<Value> {
        let mut body = self.input.read(kind, &[keys, &["revision"]].concat())?;
        let revision = self
            .if_revision
            .or_else(|| body["revision"].as_i64())
            .filter(|r| *r > 0)
            .ok_or_else(|| {
                Error::invalid_input(
                    "Supply a positive revision in the document or with --if-revision",
                )
            })?;
        body["revision"] = revision.into();
        Ok(body)
    }
}
