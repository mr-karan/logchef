use anyhow::{Context, Result};
use clap::{Args, Subcommand};
use logchef_core::Config;
use logchef_core::api::{Client, SavedView, SavedViewList};
use logchef_core::cache::resolve_unique_name;

use super::documents::{
    DeleteArgs, Input, Output, RevisionInput, SourceArgs, Target, require_token,
};
use crate::cli::GlobalArgs;
use crate::session;
use crate::ui::WriteAction;

#[derive(Args)]
#[command(
    after_help = "Writes require an API token with saved_views:write. OAuth sign-in can only write alerts.

  logchef views list -t platform -S app-logs
  logchef views get 7 -t 2 -S 2 --output json
  logchef views update 7 -t 2 -S 2 --if-revision 1 -f view.json"
)]
pub struct ViewsArgs {
    #[command(subcommand)]
    command: ViewsCommand,
    #[command(flatten)]
    source: SourceArgs,
    #[arg(long, global = true, default_value = "text")]
    output: Output,
}

#[derive(Subcommand)]
enum ViewsCommand {
    /// List personal, team and source views
    List,
    /// Read one Explorer view
    Get(Target),
    /// Create from name, description, scope, definition and optional is_default (API token with saved_views:write)
    Create(Input),
    /// Replace name, description and definition (API token with saved_views:write)
    Update {
        #[command(flatten)]
        view: Target,
        #[command(flatten)]
        input: RevisionInput,
    },
    /// Delete a view (API token with saved_views:write)
    Delete {
        #[command(flatten)]
        view: Target,
        #[command(flatten)]
        delete: DeleteArgs,
    },
    /// Use this view by default in its scope (API token with saved_views:write)
    SetDefault(Target),
    /// Stop using this view by default (API token with saved_views:write)
    ClearDefault(Target),
}

fn summary(view: SavedView) {
    println!(
        "View {}: {} ({}, revision {}, default {})",
        view.id, view.name, view.scope, view.rest["revision"], view.is_default
    );
}

pub async fn run(args: ViewsArgs, global: GlobalArgs) -> Result<()> {
    let config = Config::load().context("Failed to load config")?;
    let s = session::authed(&config, &global)?;
    let client = &s.client;
    let version = global.output_version;
    if !matches!(args.command, ViewsCommand::List | ViewsCommand::Get(_)) {
        require_token(&s, &global, "saved_views:write")?;
    }
    let (team, source) = args.source.resolve(&s, version).await?;
    let output = args.output;
    let resolve = async |view: Target| {
        view.resolve(
            "View",
            async { Ok(client.list_saved_views(team, source).await?.parse()?.views) },
            |v| (v.id, &v.name),
        )
        .await
    };
    let set_default = matches!(args.command, ViewsCommand::SetDefault(_));
    match args.command {
        ViewsCommand::List => output.show(client.list_saved_views(team, source).await?, |list| {
            print!("{}", render_text(&list))
        }),
        ViewsCommand::Get(view) => output.show(
            client
                .get_saved_view(team, source, resolve(view).await?)
                .await?,
            summary,
        ),
        ViewsCommand::Create(input) => {
            let body = input.read(
                "view",
                &["name", "description", "definition", "scope", "is_default"],
            )?;
            output.write(
                version,
                WriteAction::Created,
                client.create_saved_view(team, source, &body).await?,
                None,
                &[],
                summary,
            )
        }
        ViewsCommand::Update { view, input } => {
            let fields = &["name", "description", "definition"];
            let body = input.read("view update", fields)?;
            let id = resolve(view).await?;
            let before = output
                .before(version, client.get_saved_view(team, source, id))
                .await?;
            output.write(
                version,
                WriteAction::Updated,
                client.update_saved_view(team, source, id, &body).await?,
                before,
                fields,
                summary,
            )
        }
        ViewsCommand::Delete { view, delete } => {
            let id = resolve(view).await?;
            delete
                .run(
                    &format!("view {id}"),
                    client.delete_saved_view(team, source, id),
                    output,
                    version,
                )
                .await
        }
        ViewsCommand::SetDefault(view) | ViewsCommand::ClearDefault(view) => {
            let id = resolve(view).await?;
            let before = output
                .before(version, client.get_saved_view(team, source, id))
                .await?;
            output.write(
                version,
                WriteAction::Updated,
                client
                    .set_saved_view_default(team, source, id, set_default)
                    .await?,
                before,
                &["is_default"],
                summary,
            )
        }
    }
}

/// Definition keys in the order the list shows them.
const PARTS: [&str; 6] = [
    "columns",
    "sort",
    "display_mode",
    "group_by",
    "filter",
    "time_range",
];

fn render_text(list: &SavedViewList) -> String {
    if list.views.is_empty() {
        return "No saved views found.\n".to_string();
    }
    let mut out = format!(
        "{:<6} {:<30} {:<9} {:<8} SETS\n{}\n",
        "ID",
        "NAME",
        "SCOPE",
        "DEFAULT",
        "-".repeat(80)
    );
    for view in &list.views {
        // "yes" is the view the default rules pick; "scope" is the default of
        // its own scope that a narrower default outranks.
        let default = if list.default_view_id == Some(view.id) {
            "yes"
        } else if view.is_default {
            "scope"
        } else {
            ""
        };
        out.push_str(&format!(
            "{:<6} {:<30} {:<9} {:<8} {}\n",
            view.id,
            view.name,
            view.scope,
            default,
            parts(view).join(", ")
        ));
    }
    out
}

fn parts(view: &SavedView) -> Vec<&'static str> {
    PARTS
        .into_iter()
        .filter(|part| view.definition.contains_key(*part))
        .collect()
}

/// Resolves `--view` to an id. A number is an id. Any other value is a name,
/// looked up in the views the caller can see for the team and source.
pub(crate) async fn resolve_view(
    client: &Client,
    team_id: i64,
    source_id: i64,
    view: &str,
) -> Result<i64> {
    if let Ok(id) = view.parse::<i64>() {
        return Ok(id);
    }
    let list = client
        .list_saved_views(team_id, source_id)
        .await
        .context("Failed to list saved views")?;
    find_by_name(&list.parse()?, view)
}

/// Names are unique within a scope, so a name can match one view in each of
/// the three scopes. More than one match is ambiguous: pass the id instead.
fn find_by_name(list: &SavedViewList, name: &str) -> Result<i64> {
    let matches: Vec<&SavedView> = list.views.iter().filter(|v| v.name == name).collect();
    resolve_unique_name("View", name, &matches, |v| v.id, |v| v.name.clone())
        .map_err(|err| match err {
            logchef_core::Error::NotFound { .. } => logchef_core::Error::not_found(format!(
                "No view is named '{name}' for this team and source. List them with 'logchef views list'."
            )),
            logchef_core::Error::AmbiguousIdentifier { candidates, .. } => {
                let found = matches
                    .iter()
                    .map(|v| format!("  {} ({})", v.id, v.scope))
                    .collect::<Vec<_>>()
                    .join("\n");
                logchef_core::Error::ambiguous_identifier(
                    candidates,
                    format!(
                        "View '{name}' matches more than one view. Pass the id with --view:\n{found}"
                    ),
                )
            }
            other => other,
        })
        .map_err(Into::into)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn list() -> SavedViewList {
        serde_json::from_value(serde_json::json!({
            "views": [
                {"id": 3, "name": "Errors", "scope": "personal", "is_default": true,
                 "definition": {"version": 1, "columns": [{"name": "msg"}], "filter": "level=\"error\""},
                 "revision": 1},
                {"id": 7, "name": "Errors", "scope": "team", "is_default": false,
                 "definition": {"version": 1, "sort": [{"column": "ts", "desc": true}]}},
                {"id": 9, "name": "Wide", "scope": "source", "is_default": true,
                 "definition": {"version": 1, "display_mode": "table", "group_by": "level", "time_range": "1h"}}
            ],
            "default_view_id": 3
        }))
        .unwrap()
    }

    #[test]
    fn a_unique_name_resolves_to_its_id() {
        assert_eq!(find_by_name(&list(), "Wide").unwrap(), 9);
    }

    #[test]
    fn a_name_in_two_scopes_lists_both() {
        let err = find_by_name(&list(), "Errors").unwrap_err().to_string();
        assert!(err.contains("  3 (personal)"), "{err}");
        assert!(err.contains("  7 (team)"), "{err}");
    }

    #[test]
    fn an_unknown_name_names_the_list_command() {
        let err = find_by_name(&list(), "errors").unwrap_err().to_string();
        assert!(err.contains("logchef views list"), "{err}");
    }

    #[test]
    fn text_marks_defaults_and_parts() {
        let text = render_text(&list());
        let rows: Vec<Vec<&str>> = text
            .lines()
            .skip(2)
            .map(|l| l.split_whitespace().collect())
            .collect();
        assert_eq!(
            rows,
            vec![
                vec!["3", "Errors", "personal", "yes", "columns,", "filter"],
                vec!["7", "Errors", "team", "sort"],
                vec![
                    "9",
                    "Wide",
                    "source",
                    "scope",
                    "display_mode,",
                    "group_by,",
                    "time_range"
                ],
            ]
        );
    }

    #[test]
    fn json_keeps_every_field() {
        let value = serde_json::to_value(list()).unwrap();
        assert_eq!(value["views"][0]["revision"], 1);
        assert_eq!(value["default_view_id"], 3);
    }
}
