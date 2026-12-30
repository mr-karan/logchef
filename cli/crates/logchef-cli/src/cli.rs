use anyhow::Result;
use clap::{CommandFactory, Parser, Subcommand};
use tracing_subscriber::EnvFilter;

use crate::commands::{
    admin, advisor, agent, alerts, audit, auth, collections, completions, config, dashboards,
    destinations, doctor, explain, fields, find, histogram, history, investigate, open,
    provisioning, query, reports, saved_queries, schema, shares, silences, skills, sources, sql,
    tail, teams, views, whoami,
};

const LONG_ABOUT: &str = "\
Logchef CLI — search and investigate logs from your terminal.

Logchef sources are backed by ClickHouse, VictoriaLogs or Grafana Loki. Pick a
command by what you want to do:

  query      Search with LogchefQL — the portable filter language that works on
             every engine. Start here. e.g. `level=\"error\" and service=\"api\"`.
             Aggregate with a pipe: `level=\"error\" | count() by service`.
  sql        Run a raw native query when LogchefQL isn't enough: ClickHouse SQL
             for ClickHouse sources, LogsQL for VictoriaLogs sources, LogQL for
             Loki sources.
  explain    Show the ClickHouse SQL / LogsQL / LogQL a LogchefQL query compiles
             to, without running it. Great for learning and debugging filters.
  histogram  Plot log counts over time (trends, spikes, error rates).
  fields     Discover a source's fields, or the observed values of one field.
  find       Locate which source holds a given service, host, or message.
  tail       Follow matching logs live.
  alerts     List, inspect, test, backtest, and manage alert rules.

Set a default team and source once (`logchef config set team …` /
`… set source …`) so you can drop -t/-S. Every data command supports
--output json|jsonl for scripting, and --quiet for clean agent-friendly output.

New here? Run `logchef doctor` to check your setup, or `logchef skills get core`
for the full usage guide.";

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, clap::ValueEnum)]
pub enum OutputVersion {
    #[default]
    #[value(name = "1")]
    V1,
    #[value(name = "2")]
    V2,
}

impl OutputVersion {
    pub fn is_v2(self) -> bool {
        matches!(self, Self::V2)
    }
}

/// Parses `--output-version` / `LOGCHEF_OUTPUT_VERSION`, treating an empty
/// string (such as `LOGCHEF_OUTPUT_VERSION=`) as unset (`1`) rather than a
/// usage error.
#[derive(Clone)]
struct OutputVersionParser;

impl clap::builder::TypedValueParser for OutputVersionParser {
    type Value = OutputVersion;

    fn parse_ref(
        &self,
        cmd: &clap::Command,
        arg: Option<&clap::Arg>,
        value: &std::ffi::OsStr,
    ) -> std::result::Result<Self::Value, clap::Error> {
        match value.to_str() {
            Some("" | "1") => Ok(OutputVersion::V1),
            Some("2") => Ok(OutputVersion::V2),
            _ => clap::builder::EnumValueParser::<OutputVersion>::new().parse_ref(cmd, arg, value),
        }
    }

    fn possible_values(
        &self,
    ) -> Option<Box<dyn Iterator<Item = clap::builder::PossibleValue> + '_>> {
        Some(Box::new(
            <OutputVersion as clap::ValueEnum>::value_variants()
                .iter()
                .filter_map(clap::ValueEnum::to_possible_value),
        ))
    }
}

#[derive(Parser)]
#[command(name = "logchef")]
#[command(author, version, about = "Logchef CLI - search logs from your terminal", long_about = LONG_ABOUT)]
pub struct Cli {
    #[command(subcommand)]
    command: Option<Commands>,

    #[arg(
        long,
        short,
        env = "LOGCHEF_CONTEXT",
        global = true,
        help = "Use a specific context"
    )]
    context: Option<String>,

    #[arg(
        long,
        env = "LOGCHEF_SERVER_URL",
        global = true,
        help = "Override server URL"
    )]
    server: Option<String>,

    #[arg(
        long,
        env = "LOGCHEF_AUTH_TOKEN",
        global = true,
        help = "Override auth token"
    )]
    token: Option<String>,

    #[arg(long, short, global = true)]
    debug: bool,

    #[arg(
        long,
        short,
        global = true,
        help = "Suppress stderr stats, notices, highlighting, and spinners (data still goes to stdout)"
    )]
    pub quiet: bool,

    #[arg(
        long = "output-version",
        env = "LOGCHEF_OUTPUT_VERSION",
        global = true,
        default_value = "1",
        value_parser = OutputVersionParser,
        help = "Output contract version: 1 (default legacy) or 2 (structured stdout errors, envelopes, exit codes 0-8)"
    )]
    pub output_version: OutputVersion,
}

#[derive(Subcommand)]
enum Commands {
    #[command(about = "Authenticate with Logchef server")]
    Auth(auth::AuthArgs),

    #[command(about = "Execute a LogchefQL query")]
    Query(query::QueryArgs),

    #[command(
        visible_alias = "native",
        about = "Execute a raw native query (SQL for ClickHouse, LogsQL for VictoriaLogs, LogQL for Loki)"
    )]
    Sql(sql::SqlArgs),

    #[command(
        about = "Translate and validate a LogchefQL query without executing it (shows the generated ClickHouse SQL, LogsQL or LogQL)"
    )]
    Explain(explain::ExplainArgs),

    /// Cancel one of your running queries
    Cancel(investigate::CancelArgs),

    /// Get log entries around a timestamp
    Context(investigate::ContextArgs),

    /// Show server version and capabilities
    Meta(investigate::MetaArgs),

    #[command(about = "Discover fields for a source, or observed values for a field")]
    Fields(fields::FieldsArgs),

    #[command(about = "Show log counts over time as a terminal bar chart")]
    Histogram(histogram::HistogramArgs),

    #[command(about = "Show your recent query history")]
    History(history::HistoryArgs),

    #[command(about = "Open the current team/source (and optional query) in the web explorer")]
    Open(open::OpenArgs),

    #[command(about = "Manage collections, saved query links, members and team access")]
    Collections(collections::CollectionsArgs),

    #[command(name = "saved-queries", about = "List, run and manage saved queries")]
    SavedQueries(saved_queries::SavedQueriesArgs),

    #[command(about = "List and manage saved Explorer views")]
    Views(views::ViewsArgs),

    #[command(about = "Create, inspect and revoke query share links")]
    Shares(shares::SharesArgs),

    /// Show query activity by account, source or user
    Activity(admin::ActivityArgs),

    /// Read instance settings
    Settings(admin::SettingsArgs),

    /// Inspect service accounts, tokens and teams
    ServiceAccounts(admin::ServiceAccountsArgs),

    /// List your API tokens
    Tokens(admin::TokensArgs),

    /// List users and inspect human accounts
    Users(admin::UsersArgs),

    /// Export provisioning configuration
    Provisioning(provisioning::ProvisioningArgs),

    #[command(about = "List and export audit events (global admins, API token with audit:read)")]
    Audit(audit::AuditArgs),

    #[command(about = "Manage scheduled reports, inspect runs and send email")]
    Reports(reports::ReportsArgs),

    #[command(about = "List, inspect, test, backtest, and manage alert rules")]
    Alerts(alerts::AlertsArgs),

    #[command(about = "List, create, update, and delete alert silences")]
    Silences(silences::SilencesArgs),

    #[command(about = "List, export and manage dashboards")]
    Dashboards(dashboards::DashboardsArgs),

    #[command(about = "Manage notification destinations and send test messages")]
    Destinations(destinations::DestinationsArgs),

    #[command(about = "Find sources that contain a service, job, host, or message pattern")]
    Find(find::FindArgs),

    #[command(about = "Follow matching LogChefQL results")]
    Tail(tail::TailArgs),

    #[command(about = "Manage teams, memberships and source access")]
    Teams(teams::TeamsArgs),

    #[command(about = "Show current user and accessible teams")]
    Whoami(whoami::WhoamiArgs),

    #[command(about = "Inspect team sources and manage source connections")]
    Sources(sources::SourcesArgs),

    #[command(
        about = "Show schema advice for a ClickHouse source (global admins, API token with sources:read)"
    )]
    Advisor(advisor::AdvisorArgs),

    #[command(about = "Show schema for a source")]
    Schema(schema::SchemaArgs),

    #[command(about = "Diagnose config, connectivity, auth, and defaults")]
    Doctor(doctor::DoctorArgs),

    #[command(about = "Manage CLI configuration")]
    Config(config::ConfigArgs),

    #[command(about = "Preview how to connect a coding agent to Logchef")]
    Agent(agent::AgentArgs),

    #[command(about = "Show bundled skills for using Logchef")]
    Skills(skills::SkillsArgs),

    #[command(about = "Generate shell completion scripts")]
    Completions(completions::CompletionsArgs),
}

pub struct GlobalArgs {
    pub context: Option<String>,
    pub server: Option<String>,
    pub token: Option<String>,
    pub quiet: bool,
    pub output_version: OutputVersion,
}

impl Cli {
    pub async fn run(self) -> Result<()> {
        let filter = if self.debug {
            EnvFilter::new("debug")
        } else {
            EnvFilter::try_from_default_env().unwrap_or_else(|_| EnvFilter::new("warn"))
        };

        tracing_subscriber::fmt()
            .with_env_filter(filter)
            .with_target(false)
            .with_writer(std::io::stderr)
            .init();

        let quiet = self.quiet;
        let run_update_check = wants_update_check(self.command.as_ref());

        let global = GlobalArgs {
            context: self.context,
            server: self.server,
            token: self.token,
            quiet: self.quiet,
            output_version: self.output_version,
        };

        let result = match self.command {
            Some(Commands::Auth(args)) => auth::run(args, global).await,
            Some(Commands::Query(args)) => query::run(args, global).await,
            Some(Commands::Sql(args)) => sql::run(args, global).await,
            Some(Commands::Explain(args)) => explain::run(args, global).await,
            Some(Commands::Meta(args)) => investigate::meta(args, global).await,
            Some(Commands::Context(args)) => investigate::context(args, global).await,
            Some(Commands::Cancel(args)) => investigate::cancel(args, global).await,
            Some(Commands::Provisioning(args)) => provisioning::run(args, global).await,
            Some(Commands::Users(args)) => admin::users(args, global).await,
            Some(Commands::Tokens(args)) => admin::tokens(args, global).await,
            Some(Commands::ServiceAccounts(args)) => admin::service_accounts(args, global).await,
            Some(Commands::Settings(args)) => admin::settings(args, global).await,
            Some(Commands::Activity(args)) => admin::activity(args, global).await,
            Some(Commands::Fields(args)) => fields::run(args, global).await,
            Some(Commands::Histogram(args)) => histogram::run(args, global).await,
            Some(Commands::History(args)) => history::run(args, global).await,
            Some(Commands::Open(args)) => open::run(args, global).await,
            Some(Commands::Collections(args)) => collections::run(args, global).await,
            Some(Commands::SavedQueries(args)) => saved_queries::run(args, global).await,
            Some(Commands::Views(args)) => views::run(args, global).await,
            Some(Commands::Shares(args)) => shares::run(args, global).await,
            Some(Commands::Audit(args)) => audit::run(args, global).await,
            Some(Commands::Reports(args)) => reports::run(args, global).await,
            Some(Commands::Alerts(args)) => alerts::run(args, global).await,
            Some(Commands::Silences(args)) => silences::run(args, global).await,
            Some(Commands::Dashboards(args)) => dashboards::run(args, global).await,
            Some(Commands::Destinations(args)) => destinations::run(args, global).await,
            Some(Commands::Find(args)) => find::run(args, global).await,
            Some(Commands::Tail(args)) => tail::run(args, global).await,
            Some(Commands::Teams(args)) => teams::run(args, global).await,
            Some(Commands::Whoami(args)) => whoami::run(args, global).await,
            Some(Commands::Sources(args)) => sources::run(args, global).await,
            Some(Commands::Advisor(args)) => advisor::run(args, global).await,
            Some(Commands::Schema(args)) => schema::run(args, global).await,
            Some(Commands::Doctor(args)) => doctor::run(args, global).await,
            Some(Commands::Config(args)) => config::run(args).await,
            Some(Commands::Agent(args)) => agent::run(args, global).await,
            Some(Commands::Skills(args)) => skills::run(args).await,
            Some(Commands::Completions(args)) => completions::run(args).await,
            None => {
                let show_banner = !quiet
                    && logchef_core::Config::load()
                        .map(|c| c.show_banner)
                        .unwrap_or(true);
                crate::banner::print_banner(show_banner);
                let mut cmd = Cli::command();
                cmd.print_help()?;
                println!();
                Ok(())
            }
        };

        // Fire the update notifier only after a successful command, and never
        // for `completions`. It self-gates (config/TTY/quiet/env) and is
        // time-boxed, so it never delays or breaks the command.
        if result.is_ok() && run_update_check {
            crate::update::check_and_notify(quiet).await;
        }

        result
    }
}

/// Whether to run the update notifier after `command`. The completions
/// command emits a script, and the agent preview and `--dry-run` commands
/// promise to write nothing locally (the notifier writes a cache file).
fn wants_update_check(command: Option<&Commands>) -> bool {
    match command {
        Some(Commands::Completions(_) | Commands::Agent(_)) => false,
        Some(Commands::Skills(args)) => !args.is_dry_run(),
        Some(Commands::Alerts(args)) => !args.is_dry_run(),
        _ => true,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::{BTreeMap, BTreeSet};

    use clap::Command;
    use serde::Deserialize;

    const PARITY_MANIFEST_JSON: &str = include_str!("../../../../internal/parity/manifest.json");
    const CORE_SKILL_MD: &str = include_str!("../../../../.agents/skills/logchef/SKILL.md");

    /// Top-level commands whose whole subtree is local, so they need no entry
    /// in internal/parity/manifest.json. A new subcommand under one of these
    /// that calls the server must be mapped by hand; this check won't flag it.
    const CLI_LOCAL: &[&str] = &[
        "auth",
        "config",
        "doctor",
        "open",
        "agent",
        "skills",
        "completions",
    ];

    #[derive(Deserialize)]
    #[serde(untagged)]
    enum StringOrVec {
        One(String),
        Many(Vec<String>),
    }

    impl StringOrVec {
        fn as_slice(&self) -> Vec<&str> {
            match self {
                StringOrVec::One(s) => vec![s.as_str()],
                StringOrVec::Many(v) => v.iter().map(String::as_str).collect(),
            }
        }
    }

    // Only the fields this test reads. The Go parity test parses the
    // manifest strictly, so a new field there needs no change here.
    #[derive(Deserialize)]
    struct ManifestEntry {
        route: String,
        tier: String,
        #[serde(default)]
        cli: Option<StringOrVec>,
    }

    fn update_check_for(args: &[&str]) -> bool {
        let cli = Cli::try_parse_from(args).unwrap();
        wants_update_check(cli.command.as_ref())
    }

    #[test]
    fn read_only_commands_skip_the_update_check() {
        assert!(!update_check_for(&["logchef", "completions", "bash"]));
        assert!(!update_check_for(&["logchef", "agent", "setup"]));
        assert!(!update_check_for(&[
            "logchef",
            "skills",
            "install",
            "--dry-run"
        ]));
        assert!(update_check_for(&["logchef", "skills", "install"]));
        assert!(update_check_for(&["logchef", "skills", "list"]));
        assert!(!update_check_for(&[
            "logchef",
            "alerts",
            "create",
            "-f",
            "rule.json",
            "--dry-run"
        ]));
        assert!(!update_check_for(&[
            "logchef",
            "alerts",
            "update",
            "4",
            "-f",
            "patch.json",
            "--dry-run"
        ]));
        assert!(update_check_for(&[
            "logchef",
            "alerts",
            "create",
            "-f",
            "rule.json"
        ]));
        assert!(update_check_for(&[
            "logchef",
            "alerts",
            "update",
            "4",
            "-f",
            "patch.json"
        ]));
    }

    /// Resolves a manifest `cli` spec (subcommand path + optional named flags,
    /// e.g. `alerts create --dry-run` or `sql --output csv`) against `root`
    /// (`Cli::command()`), returning the resolved leaf subcommand path.
    fn resolve_cli_spec(root: &Command, spec: &str) -> std::result::Result<String, String> {
        let tokens: Vec<&str> = spec.split_whitespace().collect();
        if tokens.is_empty() {
            return Err("empty cli spec".to_string());
        }

        let mut cmd = root;
        let mut path = Vec::new();
        let mut idx = 0;

        while idx < tokens.len() && !tokens[idx].starts_with('-') {
            let tok = tokens[idx];
            match cmd
                .get_subcommands()
                .find(|sub| sub.get_name() == tok && sub.get_name() != "help")
            {
                Some(sub) => {
                    path.push(sub.get_name());
                    cmd = sub;
                    idx += 1;
                }
                None => {
                    let under = if path.is_empty() {
                        "logchef".to_string()
                    } else {
                        format!("logchef {}", path.join(" "))
                    };
                    return Err(format!("subcommand '{tok}' does not exist under '{under}'"));
                }
            }
        }

        if path.is_empty() {
            return Err("cli spec must start with a subcommand".to_string());
        }
        if cmd.is_subcommand_required_set() {
            return Err(format!("'{}' requires a leaf subcommand", path.join(" ")));
        }

        while idx < tokens.len() {
            let flag_tok = tokens[idx];
            let Some(rest) = flag_tok.strip_prefix("--") else {
                return Err(format!(
                    "expected a long flag starting with '--', got '{flag_tok}'"
                ));
            };
            let (flag_name, inline_val) = match rest.split_once('=') {
                Some((n, v)) => (n, Some(v)),
                None => (rest, None),
            };
            let arg = cmd
                .get_arguments()
                .chain(root.get_arguments().filter(|a| a.is_global_set()))
                .find(|a| {
                    a.get_long() == Some(flag_name)
                        || a.get_visible_aliases()
                            .is_some_and(|aliases| aliases.contains(&flag_name))
                })
                .ok_or_else(|| {
                    format!(
                        "flag '--{flag_name}' does not exist on 'logchef {}'",
                        path.join(" ")
                    )
                })?;

            idx += 1;
            let takes_value = arg.get_action().takes_values();
            if takes_value {
                let value = match inline_val {
                    Some(v) => Some(v),
                    None if idx < tokens.len() && !tokens[idx].starts_with('-') => {
                        let v = tokens[idx];
                        idx += 1;
                        Some(v)
                    }
                    None => None,
                };
                if let Some(val) = value {
                    let possible = arg.get_possible_values();
                    if !possible.is_empty() && !possible.iter().any(|pv| pv.matches(val, false)) {
                        let valid: Vec<&str> = possible.iter().map(|pv| pv.get_name()).collect();
                        return Err(format!(
                            "value '{val}' is not valid for '--{flag_name}' on 'logchef {}' (valid: {})",
                            path.join(" "),
                            valid.join(", ")
                        ));
                    }
                }
            } else if inline_val.is_some() {
                return Err(format!(
                    "boolean flag '--{flag_name}' on 'logchef {}' does not take a value",
                    path.join(" ")
                ));
            }
        }

        Ok(path.join(" "))
    }

    fn collect_leaf_subcommands(cmd: &Command, prefix: &[&str], out: &mut BTreeSet<String>) {
        let children: Vec<&Command> = cmd
            .get_subcommands()
            .filter(|sub| sub.get_name() != "help")
            .collect();
        if children.is_empty() {
            if !prefix.is_empty() {
                out.insert(prefix.join(" "));
            }
            return;
        }
        if !prefix.is_empty() && !cmd.is_subcommand_required_set() {
            out.insert(prefix.join(" "));
        }
        for sub in children {
            let mut next = prefix.to_vec();
            next.push(sub.get_name());
            collect_leaf_subcommands(sub, &next, out);
        }
    }

    fn is_ident_byte(b: u8) -> bool {
        b.is_ascii_alphanumeric() || b == b'-' || b == b'_'
    }

    /// Reports whether `haystack` contains `needle` bounded on both sides by
    /// non-identifier characters (so `history` does not match `alert-history`).
    fn contains_phrase_bounded(haystack: &str, needle: &str) -> bool {
        let bytes = haystack.as_bytes();
        let mut start = 0;
        while let Some(rel) = haystack[start..].find(needle) {
            let pos = start + rel;
            let end = pos + needle.len();
            let left_ok = pos == 0 || !is_ident_byte(bytes[pos - 1]);
            let right_ok = end == bytes.len() || !is_ident_byte(bytes[end]);
            if left_ok && right_ok {
                return true;
            }
            start = pos + 1;
        }
        false
    }

    /// Splits the first column of a Markdown table row (`| col1 | col2 |`),
    /// respecting escaped `\|` pipes inside the cell.
    fn markdown_first_cell(line: &str) -> Option<&str> {
        let trimmed = line.trim_start();
        let rest = trimmed.strip_prefix('|')?;
        let bytes = rest.as_bytes();
        for i in 0..bytes.len() {
            if bytes[i] == b'|' && (i == 0 || bytes[i - 1] != b'\\') {
                return Some(&rest[..i]);
            }
        }
        None
    }

    fn line_mentions_command(line: &str, cmd_tokens: &[&str]) -> bool {
        if cmd_tokens.len() == 1 {
            return contains_phrase_bounded(line, &format!("logchef {}", cmd_tokens[0]));
        }

        let full = format!("logchef {}", cmd_tokens.join(" "));
        if contains_phrase_bounded(line, &full) {
            return true;
        }

        // Support compact documentation forms used in SKILL.md's cheat-sheet table:
        // 1. Pipe alternation: `logchef alerts test\|backtest\|create\|update...`
        // 2. Same-cell slash shorthand: | `logchef alerts list` / `get <id>` / `history <id>` |
        if cmd_tokens.len() == 2 {
            let (parent, sub) = (cmd_tokens[0], cmd_tokens[1]);
            let parent_prefix = format!("logchef {parent} ");
            let mut search = 0;
            while let Some(rel) = line[search..].find(&parent_prefix) {
                let pos = search + rel;
                let left_ok = pos == 0 || !is_ident_byte(line.as_bytes()[pos - 1]);
                if left_ok {
                    let after = &line[pos + parent_prefix.len()..];
                    let token_end = after
                        .find(|c: char| c.is_whitespace() || c == '`')
                        .unwrap_or(after.len());
                    let token = &after[..token_end];
                    let normalized = token.replace("\\|", "|");
                    if normalized.split('|').any(|part| part == sub) {
                        return true;
                    }
                }
                search = pos + 1;
            }

            if let Some(cell) = markdown_first_cell(line) {
                let has_parent = contains_phrase_bounded(cell, &format!("logchef {parent}"));
                let has_backticked_sub = cell.contains(&format!("`{sub} "))
                    || cell.contains(&format!("`{sub}`"))
                    || cell.contains(&format!("`{sub}<"))
                    || cell.contains(&format!("`{sub}["));
                if has_parent && has_backticked_sub {
                    return true;
                }
            }
        }

        false
    }

    fn skill_documents_command(skill: &str, spec: &str) -> bool {
        let tokens: Vec<&str> = spec.split_whitespace().collect();
        let split = tokens
            .iter()
            .position(|t| t.starts_with('-'))
            .unwrap_or(tokens.len());
        let cmd_tokens = &tokens[..split];
        let flag_tokens = &tokens[split..];
        let flag_phrase = flag_tokens.join(" ");

        skill.lines().any(|line| {
            line_mentions_command(line, cmd_tokens)
                && (flag_tokens.is_empty() || contains_phrase_bounded(line, &flag_phrase))
        })
    }

    #[test]
    fn cli_parity_manifest_and_skills() {
        let entries: Vec<ManifestEntry> = serde_json::from_str(PARITY_MANIFEST_JSON)
            .expect("failed to parse internal/parity/manifest.json");
        let root = Cli::command();

        let mut problems = Vec::new();
        let mut manifest_leaves: BTreeMap<String, Vec<String>> = BTreeMap::new();

        // 1. Every `cli` value resolves against Cli::command(), including named flags.
        // 2. Every manifested Tier A CLI command appears in .agents/skills/logchef/SKILL.md.
        for entry in &entries {
            let Some(cli_specs) = &entry.cli else {
                continue;
            };
            for spec in cli_specs.as_slice() {
                match resolve_cli_spec(&root, spec) {
                    Ok(leaf) => {
                        manifest_leaves
                            .entry(leaf)
                            .or_default()
                            .push(entry.route.clone());
                    }
                    Err(err) => {
                        problems.push(format!(
                            "manifest route '{}' has invalid cli '{}': {}; fix internal/parity/manifest.json or update clap in cli.rs",
                            entry.route, spec, err
                        ));
                    }
                }

                if entry.tier == "A" && !skill_documents_command(CORE_SKILL_MD, spec) {
                    problems.push(format!(
                        "Tier A CLI command '{}' (route '{}') is not documented in .agents/skills/logchef/SKILL.md; document it there and run cli/scripts/sync-skill.sh",
                        spec, entry.route
                    ));
                }
            }
        }

        // 3. Every leaf clap subcommand appears in the manifest or in CLI_LOCAL.
        let top_commands: BTreeSet<&str> = root
            .get_subcommands()
            .filter(|s| s.get_name() != "help")
            .map(|s| s.get_name())
            .collect();
        for local in CLI_LOCAL {
            if !top_commands.contains(local) {
                problems.push(format!(
                    "CLI_LOCAL entry '{local}' is not a top-level command in Cli::command(); remove it from CLI_LOCAL"
                ));
            }
        }

        let mut all_leaves = BTreeSet::new();
        collect_leaf_subcommands(&root, &[], &mut all_leaves);
        for leaf in &all_leaves {
            let top = leaf.split_whitespace().next().unwrap_or("");
            let is_local = CLI_LOCAL.contains(&top);
            let in_manifest = manifest_leaves.contains_key(leaf);
            if !is_local && !in_manifest {
                problems.push(format!(
                    "CLI leaf subcommand '{leaf}' is not mapped in internal/parity/manifest.json and not in CLI_LOCAL; map it to its HTTP route in manifest.json or add it to CLI_LOCAL if purely local"
                ));
            }
            if is_local && in_manifest {
                problems.push(format!(
                    "CLI leaf subcommand '{leaf}' is in both CLI_LOCAL and internal/parity/manifest.json ({:?}); keep local commands only in CLI_LOCAL",
                    manifest_leaves[leaf]
                ));
            }
        }

        assert!(
            problems.is_empty(),
            "CLI parity check failed with {} problem(s):\n  - {}",
            problems.len(),
            problems.join("\n  - ")
        );
    }

    #[test]
    fn cli_parity_helpers_reject_bad_inputs() {
        let root = Cli::command();

        assert!(resolve_cli_spec(&root, "alerts create --dry-run").is_ok());
        assert!(resolve_cli_spec(&root, "sql --output csv").is_ok());
        assert!(resolve_cli_spec(&root, "advisor --refresh").is_ok());

        assert!(resolve_cli_spec(&root, "alerts nonexistent").is_err());
        assert!(resolve_cli_spec(&root, "alerts create --nonexistent-flag").is_err());
        assert!(resolve_cli_spec(&root, "sql --output bogus").is_err());
        assert!(resolve_cli_spec(&root, "alerts").is_err());
        assert!(resolve_cli_spec(&root, "alerts create --dry-run=yes").is_err());

        // Prose mentioning "alert history" must not satisfy the `history` command.
        assert!(!skill_documents_command(
            "Read alert history for the last 24h.",
            "history"
        ));
        // A two-word command needs the `logchef` prefix, as in a shell line.
        for prose in [
            "Open the alerts list page in the UI.",
            "Use `alerts list` there.",
            "kubectl alerts list",
        ] {
            assert!(!skill_documents_command(prose, "alerts list"), "{prose}");
        }
        assert!(skill_documents_command(
            "Run `logchef alerts list`.",
            "alerts list"
        ));
        assert!(!skill_documents_command(
            CORE_SKILL_MD,
            "dashboards nonexistent"
        ));
        assert!(!skill_documents_command(
            CORE_SKILL_MD,
            "saved-queries nonexistent"
        ));
        assert!(!skill_documents_command(CORE_SKILL_MD, "sql --nonexistent"));
    }

    #[test]
    fn output_version_defaults_to_v1_and_accepts_v1_or_v2() {
        let default_cli = Cli::try_parse_from(["logchef", "teams"]).unwrap();
        assert_eq!(default_cli.output_version, OutputVersion::V1);

        let v1_cli = Cli::try_parse_from(["logchef", "--output-version", "1", "teams"]).unwrap();
        assert_eq!(v1_cli.output_version, OutputVersion::V1);

        let v2_cli = Cli::try_parse_from(["logchef", "teams", "--output-version", "2"]).unwrap();
        assert_eq!(v2_cli.output_version, OutputVersion::V2);

        let empty_cli = Cli::try_parse_from(["logchef", "--output-version", "", "teams"]).unwrap();
        assert_eq!(empty_cli.output_version, OutputVersion::V1);

        assert!(Cli::try_parse_from(["logchef", "--output-version", "3", "teams"]).is_err());
    }
}
