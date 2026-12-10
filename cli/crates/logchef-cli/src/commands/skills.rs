use std::path::{Path, PathBuf};

use anyhow::{Context, Result};
use clap::{Args, Subcommand, ValueEnum};
use include_dir::{Dir, include_dir};
use serde::{Deserialize, Serialize};

/// A skill the CLI bundles. Each is embedded at compile time so its content
/// always matches the installed CLI version. The files live INSIDE the crate
/// rather than being pulled from the repo-root `.agents/skills`: an embed path
/// that escapes the Cargo workspace breaks `cross` release builds, which mount
/// only the workspace. `scripts/sync-skill.sh`, CI and the test below keep the
/// copies in sync.
struct Skill {
    name: &'static str,
    /// One-line description surfaced by `skills list`.
    description: &'static str,
    dir: &'static Dir<'static>,
}

static CORE_DIR: Dir<'_> = include_dir!("$CARGO_MANIFEST_DIR/skill");
static SETUP_DIR: Dir<'_> = include_dir!("$CARGO_MANIFEST_DIR/skill-setup");

static SKILLS: [Skill; 2] = [
    Skill {
        name: "core",
        description: "Logchef CLI usage, LogchefQL/SQL/LogsQL query syntax, and log investigation workflows",
        dir: &CORE_DIR,
    },
    Skill {
        name: "setup",
        description: "Set up saved queries, views, alert rules, silences and reports for an app from its repository, previewed and confirmed before any write",
        dir: &SETUP_DIR,
    },
];

#[derive(Args)]
#[command(after_help = "EXAMPLES:
  # List the bundled skills
  logchef skills list

  # Print the core usage guide (LogchefQL/SQL/LogsQL, workflows)
  logchef skills get core

  # Print the guide for setting up Logchef for an app from its repository
  logchef skills get setup

  # Include every reference file (full syntax reference)
  logchef skills get core --full

  # Feed the guide to an agent as JSON
  logchef skills get core --json

  # Install both skills in ~/.claude/skills and ~/.agents/skills
  logchef skills install

  # Install the core skill for Claude Code under the current directory
  logchef skills install core --agent claude --project

  # Install into a specific skills directory
  logchef skills install --dir ~/.config/opencode/skills")]
pub struct SkillsArgs {
    #[command(subcommand)]
    command: Option<SkillsCommand>,

    /// Output machine-readable JSON.
    #[arg(long, global = true)]
    json: bool,
}

#[derive(Subcommand)]
enum SkillsCommand {
    /// List available skills.
    List,

    /// Print a skill's content.
    Get {
        /// Skill name: `core` or `setup`.
        name: String,

        /// Append every reference file under `references/`.
        #[arg(long)]
        full: bool,
    },

    /// Install skills into agent skill directories, or refresh ones installed
    /// earlier.
    Install(InstallArgs),
}

#[derive(Args)]
struct InstallArgs {
    /// Skills to install: `core`, `setup`. Default: all bundled skills.
    names: Vec<String>,

    /// Agent to install for. Repeat for several. Default: all.
    #[arg(long = "agent", value_enum, conflicts_with = "dir")]
    agents: Vec<Agent>,

    /// Install into the current directory instead of your home directory.
    #[arg(long, conflicts_with = "dir")]
    project: bool,

    /// Install into this skills directory instead.
    #[arg(long, value_name = "PATH")]
    dir: Option<PathBuf>,

    /// Replace a skill folder that `logchef skills install` did not create.
    #[arg(long)]
    force: bool,
}

#[derive(Clone, Copy, PartialEq, Eq, ValueEnum)]
enum Agent {
    /// Claude Code: `.claude/skills`.
    Claude,
    /// Agents that read `.agents/skills`.
    Agents,
}

impl Agent {
    fn config_dir(self) -> &'static str {
        match self {
            Agent::Claude => ".claude",
            Agent::Agents => ".agents",
        }
    }
}

/// Written into each installed skill folder. Marks the folder as ours, so a
/// later install refreshes it without `--force`.
const MARKER_FILE: &str = ".logchef-skill.json";
const MARKER_OWNER: &str = "logchef skills install";

#[derive(Serialize, Deserialize)]
struct Marker {
    installed_by: String,
    version: String,
}

#[derive(Serialize)]
struct InstallOutput {
    skill: String,
    path: PathBuf,
    /// `installed`, `updated` (refreshed an earlier install), or `replaced`
    /// (overwrote a foreign folder with `--force`).
    status: &'static str,
    version: &'static str,
}

#[derive(Serialize)]
struct SkillListEntry {
    name: &'static str,
    description: &'static str,
}

#[derive(Serialize)]
struct SkillGetOutput {
    name: String,
    content: String,
    references: std::collections::BTreeMap<String, String>,
}

pub async fn run(args: SkillsArgs) -> Result<()> {
    match args.command {
        None | Some(SkillsCommand::List) => list(args.json),
        Some(SkillsCommand::Get { name, full }) => get(&name, full, args.json),
        Some(SkillsCommand::Install(install_args)) => install(install_args, args.json),
    }
}

fn find_skill(name: &str) -> Result<&'static Skill> {
    SKILLS
        .iter()
        .find(|skill| skill.name == name)
        .ok_or_else(|| {
            let names: Vec<&str> = SKILLS.iter().map(|skill| skill.name).collect();
            anyhow::anyhow!(
                "Unknown skill '{}'. Valid skills: {}",
                name,
                names.join(", ")
            )
        })
}

fn list(json: bool) -> Result<()> {
    let entries: Vec<SkillListEntry> = SKILLS
        .iter()
        .map(|skill| SkillListEntry {
            name: skill.name,
            description: skill.description,
        })
        .collect();

    if json {
        println!("{}", serde_json::to_string_pretty(&entries)?);
    } else {
        for entry in &entries {
            println!("{}\t{}", entry.name, entry.description);
        }
    }

    Ok(())
}

fn get(name: &str, full: bool, json: bool) -> Result<()> {
    let skill = find_skill(name)?;

    let content = skill
        .dir
        .get_file("SKILL.md")
        .and_then(|file| file.contents_utf8())
        .ok_or_else(|| anyhow::anyhow!("Embedded skill '{name}' is missing SKILL.md"))?;

    if json {
        let output = SkillGetOutput {
            name: name.to_string(),
            content: content.to_string(),
            references: reference_files(skill.dir).collect(),
        };
        println!("{}", serde_json::to_string_pretty(&output)?);
        return Ok(());
    }

    print!("{}", content);
    if !content.ends_with('\n') {
        println!();
    }

    if full {
        for (path, body) in reference_files(skill.dir) {
            println!("\n---\n# references/{}\n", path);
            print!("{}", body);
            if !body.ends_with('\n') {
                println!();
            }
        }
    }

    Ok(())
}

/// Returns a skill's embedded reference files as `(file_name, content)`
/// pairs, sorted by name for deterministic output.
fn reference_files(dir: &'static Dir<'static>) -> impl Iterator<Item = (String, String)> {
    let mut files: Vec<(String, String)> = dir
        .get_dir("references")
        .into_iter()
        .flat_map(|dir| dir.files())
        .filter_map(|file| {
            let name = file.path().file_name()?.to_string_lossy().into_owned();
            let body = file.contents_utf8()?.to_string();
            Some((name, body))
        })
        .collect();
    files.sort_by(|a, b| a.0.cmp(&b.0));
    files.into_iter()
}

fn install(args: InstallArgs, json: bool) -> Result<()> {
    let skills: Vec<&Skill> = if args.names.is_empty() {
        SKILLS.iter().collect()
    } else {
        args.names
            .iter()
            .map(|name| find_skill(name))
            .collect::<Result<_>>()?
    };
    let roots = install_roots(&args)?;

    let mut installed = Vec::new();
    let mut failed = Vec::new();
    for root in &roots {
        for skill in &skills {
            match install_skill(skill, root, args.force) {
                Ok(output) => installed.push(output),
                Err(err) => failed.push(format!("{}: {err:#}", root.display())),
            }
        }
    }

    if json {
        println!("{}", serde_json::to_string_pretty(&installed)?);
    } else {
        for output in &installed {
            println!("{:<9} {}", output.status, output.path.display());
        }
    }

    if !failed.is_empty() {
        anyhow::bail!("Could not install:\n  {}", failed.join("\n  "));
    }
    Ok(())
}

/// The skills directories to install into: `--dir`, or `skills/` under each
/// selected agent's config folder in the home or current directory.
fn install_roots(args: &InstallArgs) -> Result<Vec<PathBuf>> {
    if let Some(dir) = &args.dir {
        return Ok(vec![dir.clone()]);
    }
    let base = if args.project {
        std::env::current_dir().context("Could not read the current directory")?
    } else {
        directories::BaseDirs::new()
            .map(|dirs| dirs.home_dir().to_path_buf())
            .ok_or_else(|| anyhow::anyhow!("Could not determine your home directory; use --dir"))?
    };
    let selected = if args.agents.is_empty() {
        &[Agent::Claude, Agent::Agents][..]
    } else {
        &args.agents[..]
    };
    let mut roots: Vec<PathBuf> = Vec::new();
    for agent in selected {
        let root = base.join(agent.config_dir()).join("skills");
        if !roots.contains(&root) {
            roots.push(root);
        }
    }
    Ok(roots)
}

/// Assemble the new skill in a staging folder before moving it into place.
fn install_skill(skill: &Skill, root: &Path, force: bool) -> Result<InstallOutput> {
    let folder = skill_folder_name(skill)?;
    let dest = root.join(folder);

    let status = match std::fs::symlink_metadata(&dest) {
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => "installed",
        Err(err) => return Err(err).with_context(|| format!("Could not read {}", dest.display())),
        Ok(meta) if meta.is_dir() && is_ours(&dest) => "updated",
        Ok(_) if force => "replaced",
        Ok(_) => anyhow::bail!(
            "{} exists and was not created by `logchef skills install`; rerun with --force to replace it",
            dest.display()
        ),
    };

    std::fs::create_dir_all(root)
        .with_context(|| format!("Could not create {}", root.display()))?;
    let pid = std::process::id();
    let staging = root.join(format!(".{folder}.logchef-new-{pid}"));
    let previous = root.join(format!(".{folder}.logchef-old-{pid}"));
    remove_path(&staging)?;

    let staged = write_embedded(skill.dir, &staging).and_then(|()| {
        let marker = Marker {
            installed_by: MARKER_OWNER.to_string(),
            version: env!("CARGO_PKG_VERSION").to_string(),
        };
        std::fs::write(
            staging.join(MARKER_FILE),
            serde_json::to_string_pretty(&marker)? + "\n",
        )?;
        Ok(())
    });
    if let Err(err) = staged {
        let _ = remove_path(&staging);
        return Err(err).with_context(|| format!("Could not write {}", staging.display()));
    }

    if status != "installed" {
        // Renaming a symlink moves the link, never the folder it points to.
        std::fs::rename(&dest, &previous)
            .with_context(|| format!("Could not move aside {}", dest.display()))?;
    }
    if let Err(err) = std::fs::rename(&staging, &dest) {
        if status != "installed" {
            let _ = std::fs::rename(&previous, &dest);
        }
        let _ = remove_path(&staging);
        return Err(err)
            .with_context(|| format!("Could not move the new copy to {}", dest.display()));
    }
    if status != "installed" {
        remove_path(&previous)?;
    }

    Ok(InstallOutput {
        skill: folder.to_string(),
        path: dest,
        status,
        version: env!("CARGO_PKG_VERSION"),
    })
}

/// The skill's `name` from its SKILL.md frontmatter, which agents expect to
/// match the folder name.
fn skill_folder_name(skill: &Skill) -> Result<&'static str> {
    skill
        .dir
        .get_file("SKILL.md")
        .and_then(|file| file.contents_utf8())
        .and_then(|content| {
            content
                .strip_prefix("---\n")?
                .lines()
                .take_while(|line| *line != "---")
                .find_map(|line| line.strip_prefix("name:"))
        })
        .map(str::trim)
        .filter(|name| !name.is_empty())
        .ok_or_else(|| anyhow::anyhow!("Embedded skill '{}' has no frontmatter name", skill.name))
}

fn is_ours(dir: &Path) -> bool {
    std::fs::read_to_string(dir.join(MARKER_FILE))
        .ok()
        .and_then(|text| serde_json::from_str::<Marker>(&text).ok())
        .is_some_and(|marker| marker.installed_by == MARKER_OWNER)
}

fn write_embedded(dir: &Dir<'_>, dest: &Path) -> Result<()> {
    std::fs::create_dir_all(dest)?;
    for file in dir.files() {
        let path = dest.join(file.path());
        if let Some(parent) = path.parent() {
            std::fs::create_dir_all(parent)?;
        }
        std::fs::write(&path, file.contents())?;
    }
    for child in dir.dirs() {
        write_embedded(child, dest)?;
    }
    Ok(())
}

/// Removes a file, a symlink (not its target) or a folder, if present.
fn remove_path(path: &Path) -> Result<()> {
    let result = match std::fs::symlink_metadata(path) {
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => return Ok(()),
        Err(err) => Err(err),
        Ok(meta) if meta.is_dir() => std::fs::remove_dir_all(path),
        Ok(_) => std::fs::remove_file(path),
    };
    result.with_context(|| format!("Could not remove {}", path.display()))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeMap;
    use std::path::{Path, PathBuf};

    #[test]
    fn lists_the_core_and_setup_skills() {
        let names: Vec<&str> = SKILLS.iter().map(|skill| skill.name).collect();
        assert_eq!(names, ["core", "setup"]);
        for skill in &SKILLS {
            let content = skill
                .dir
                .get_file("SKILL.md")
                .and_then(|file| file.contents_utf8())
                .unwrap_or_else(|| panic!("{} has no SKILL.md", skill.name));
            assert!(
                content.starts_with("---\nname: "),
                "{} has no frontmatter",
                skill.name
            );
        }
    }

    /// Every embedded skill equals its canonical copy in `.agents/skills`,
    /// file for file. Run `cli/scripts/sync-skill.sh` after editing one.
    #[test]
    fn embedded_skills_match_their_canonical_copies() {
        let canonical_root = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../.agents/skills");
        for (skill, canonical) in [("core", "logchef"), ("setup", "logchef-setup")] {
            let embedded = SKILLS.iter().find(|s| s.name == skill).unwrap();
            let mut embedded_files = BTreeMap::new();
            collect_embedded(embedded.dir, &mut embedded_files);
            let mut canonical_files = BTreeMap::new();
            collect_disk(
                &canonical_root.join(canonical),
                Path::new(""),
                &mut canonical_files,
            );
            assert_eq!(
                embedded_files, canonical_files,
                "the embedded {skill} skill differs from .agents/skills/{canonical}: run cli/scripts/sync-skill.sh"
            );
        }
    }

    fn collect_embedded(dir: &Dir<'_>, out: &mut BTreeMap<PathBuf, Vec<u8>>) {
        for file in dir.files() {
            out.insert(file.path().to_path_buf(), file.contents().to_vec());
        }
        for child in dir.dirs() {
            collect_embedded(child, out);
        }
    }

    fn collect_disk(root: &Path, rel: &Path, out: &mut BTreeMap<PathBuf, Vec<u8>>) {
        for entry in std::fs::read_dir(root.join(rel)).unwrap() {
            let entry = entry.unwrap();
            let path = rel.join(entry.file_name());
            if entry.file_type().unwrap().is_dir() {
                collect_disk(root, &path, out);
            } else {
                out.insert(path.clone(), std::fs::read(root.join(&path)).unwrap());
            }
        }
    }
}
