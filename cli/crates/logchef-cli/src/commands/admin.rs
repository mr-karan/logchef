use super::documents::{Output, Target};
use crate::{cli::GlobalArgs, session};
use anyhow::Result;
use clap::{Args, Subcommand};
use logchef_core::{Config, api::User};

#[derive(Args)]
pub struct ReadArgs<T: Subcommand> {
    #[command(subcommand)]
    command: T,
    #[arg(long, global = true, default_value = "text")]
    output: Output,
}

pub type UsersArgs = ReadArgs<Users>;
pub type TokensArgs = ReadArgs<Tokens>;
pub type ServiceAccountsArgs = ReadArgs<ServiceAccounts>;
pub type SettingsArgs = ReadArgs<Settings>;
#[derive(Subcommand)]
pub(crate) enum Users {
    /// List users as a team admin, or use --admin as a global admin
    List {
        #[arg(long)]
        admin: bool,
    },
    /// Get a user by ID or full name (global admin)
    Get(Target),
}
#[derive(Subcommand)]
pub enum Tokens {
    /// List your token metadata, without token values
    List,
}
#[derive(Subcommand)]
pub enum ServiceAccounts {
    List,
    /// List token metadata for a service account
    Tokens(Target),
    /// List a service account's team assignments
    Teams(Target),
}
#[derive(Subcommand)]
pub enum Settings {
    List {
        #[arg(long)]
        category: Option<String>,
    },
    Get {
        key: String,
    },
}

fn account(u: &User) -> (i64, &str) {
    (u.id, u.full_name.as_deref().unwrap_or(&u.email))
}

pub async fn users(args: UsersArgs, global: GlobalArgs) -> Result<()> {
    let c = session::authed(&Config::load()?, &global)?.client;
    match args.command {
        Users::List { admin } => args.output.show(c.list_users(admin).await?, print_users),
        Users::Get(target) => {
            let id = target
                .resolve("user", async { c.list_users(true).await?.parse() }, account)
                .await?;
            args.output.value(c.get_user(id).await?)
        }
    }
}

fn print_users(users: Vec<User>) {
    for u in users {
        println!("{}  {}  {}", u.id, account(&u).1, u.email);
    }
}

pub async fn tokens(args: TokensArgs, global: GlobalArgs) -> Result<()> {
    let c = session::authed(&Config::load()?, &global)?.client;
    args.output.value(c.list_tokens().await?)
}

pub async fn service_accounts(args: ServiceAccountsArgs, global: GlobalArgs) -> Result<()> {
    let c = session::authed(&Config::load()?, &global)?.client;
    let resolve = async |target: Target| {
        target
            .resolve(
                "service account",
                async { c.service_accounts().await?.parse() },
                account,
            )
            .await
    };
    match args.command {
        ServiceAccounts::List => args.output.show(c.service_accounts().await?, print_users),
        ServiceAccounts::Tokens(t) => args
            .output
            .value(c.service_tokens(resolve(t).await?).await?),
        ServiceAccounts::Teams(t) => args.output.value(c.service_teams(resolve(t).await?).await?),
    }
}

pub async fn settings(args: SettingsArgs, global: GlobalArgs) -> Result<()> {
    let c = session::authed(&Config::load()?, &global)?.client;
    args.output.value(match args.command {
        Settings::List { category } => c.settings(category.as_deref()).await?,
        Settings::Get { key } => c.setting(&key).await?,
    })
}

#[derive(Args)]
pub struct ActivityArgs {
    #[arg(long)]
    days: Option<u32>,
    #[arg(long,value_parser=["human","service","all"])]
    account: Option<String>,
    #[arg(long)]
    source_id: Option<i64>,
    #[arg(long)]
    user_id: Option<i64>,
    #[arg(long, default_value = "text")]
    output: Output,
}

pub async fn activity(args: ActivityArgs, global: GlobalArgs) -> Result<()> {
    let c = session::authed(&Config::load()?, &global)?.client;
    args.output.value(
        c.query_activity(
            args.days,
            args.account.as_deref(),
            args.source_id,
            args.user_id,
        )
        .await?,
    )
}
