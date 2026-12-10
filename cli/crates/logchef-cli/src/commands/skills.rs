use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU32, Ordering};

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

  # Install both skills for Claude Code (~/.claude/skills) and other agents
  # (~/.agents/skills). Run it again after upgrading the CLI to refresh them.
  logchef skills install

  # Show what an install would write, without writing anything
  logchef skills install --dry-run

  # Install only the core skill, for Claude Code, in the current repository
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

    /// Install into this skills directory instead. An empty value is
    /// rejected (clap's path parser), so `--dir ""` never means the current
    /// directory.
    #[arg(long, value_name = "PATH")]
    dir: Option<PathBuf>,

    /// Replace a skill folder that `logchef skills install` did not create.
    #[arg(long)]
    force: bool,

    /// Report what would be installed, updated or replaced, without writing.
    #[arg(long)]
    dry_run: bool,
}

#[derive(Clone, Copy, PartialEq, Eq, ValueEnum)]
enum Agent {
    /// Claude Code: `.claude/skills`.
    Claude,
    /// Codex, OpenCode, Cursor and other agents that read `.agents/skills`.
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
    /// Lossy for a path that is not valid UTF-8, so `--json` always works.
    path: String,
    /// `installed`, `updated` (refreshed an earlier install), or `replaced`
    /// (overwrote a foreign folder with `--force`).
    status: &'static str,
    version: &'static str,
    /// Set when the command only reported what it would do.
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    dry_run: bool,
    /// The install worked but left something behind, such as the previous
    /// copy it could not remove.
    #[serde(skip_serializing_if = "Option::is_none")]
    warning: Option<String>,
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

impl SkillsArgs {
    /// `skills install --dry-run`, which must not write anything.
    pub fn is_dry_run(&self) -> bool {
        matches!(&self.command, Some(SkillsCommand::Install(args)) if args.dry_run)
    }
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
    let project = if args.project && !args.force {
        Some(std::env::current_dir().context("Could not read the current directory")?)
    } else {
        None
    };

    let mut installed = Vec::new();
    let mut failed = Vec::new();
    for root in &roots {
        if let Some(project) = &project
            && let Err(err) = ensure_within(project, root)
        {
            failed.push(format!("{err:#}"));
            continue;
        }
        for skill in &skills {
            match install_skill(&RealFs, skill, root, args.force, args.dry_run) {
                Ok(output) => installed.push(output),
                Err(err) => failed.push(format!("{}: {err:#}", root.display())),
            }
        }
    }

    if json {
        println!("{}", serde_json::to_string_pretty(&installed)?);
    } else {
        for output in &installed {
            if output.dry_run {
                println!("would {:<7} {}", dry_run_verb(output.status), output.path);
            } else {
                println!("{:<9} {}", output.status, output.path);
            }
            if let Some(warning) = &output.warning {
                eprintln!("warning: {warning}");
            }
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

/// Fails when `root`, followed through the links already on disk, ends up
/// outside `base`: `--project` writes inside the repository, so a linked
/// `.claude` or `.agents` folder that leads elsewhere needs `--force`.
fn ensure_within(base: &Path, root: &Path) -> Result<()> {
    let base_real = std::fs::canonicalize(base)
        .with_context(|| format!("Could not resolve {}", base.display()))?;
    let mut existing = root;
    while let Err(err) = std::fs::symlink_metadata(existing) {
        if err.kind() != std::io::ErrorKind::NotFound {
            return Err(err).with_context(|| format!("Could not read {}", existing.display()));
        }
        match existing.parent() {
            Some(parent) => existing = parent,
            None => return Ok(()),
        }
    }
    let real = std::fs::canonicalize(existing)
        .with_context(|| format!("Could not resolve {}", existing.display()))?;
    if real.starts_with(&base_real) {
        Ok(())
    } else {
        anyhow::bail!(
            "{} leads to {}, outside {}; rerun with --force to install there",
            root.display(),
            real.display(),
            base.display()
        )
    }
}

fn dry_run_verb(status: &str) -> &'static str {
    match status {
        "updated" => "update",
        "replaced" => "replace",
        _ => "install",
    }
}

/// Writes one skill into `root/<skill name>`. The new copy is assembled in a
/// staging folder and moved into place, so an interrupted install leaves the
/// previous copy or none, never a mix. With `dry_run`, it only reports what it
/// would do, and fails in the same cases a real install would.
fn install_skill(
    fs: &impl SwapFs,
    skill: &Skill,
    root: &Path,
    force: bool,
    dry_run: bool,
) -> Result<InstallOutput> {
    let folder = skill_folder_name(skill)?;
    let dest = root.join(folder);

    let status = match std::fs::symlink_metadata(&dest) {
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => "installed",
        Err(err) => return Err(err).with_context(|| format!("Could not read {}", dest.display())),
        // A symlink or Windows junction is never ours, even when it points at
        // a folder we installed (see `is_our_install`).
        Ok(_) if is_our_install(&dest) => "updated",
        Ok(_) if force => "replaced",
        Ok(_) => anyhow::bail!(
            "{} exists and was not created by `logchef skills install`; rerun with --force to replace it",
            dest.display()
        ),
    };

    let mut output = InstallOutput {
        skill: folder.to_string(),
        path: dest.display().to_string(),
        status,
        version: env!("CARGO_PKG_VERSION"),
        dry_run,
        warning: None,
    };
    if dry_run {
        return Ok(output);
    }

    std::fs::create_dir_all(root)
        .with_context(|| format!("Could not create {}", root.display()))?;
    let staging = reserve_staging(root, folder)?;
    if let Err(err) = write_skill(skill.dir, &staging) {
        let err = err.context(format!("Could not write {}", staging.display()));
        return Err(discard(fs, &staging, err));
    }

    let backup = match status {
        "installed" => None,
        _ => match unique_sibling(root, folder, "old") {
            Ok(backup) => Some(backup),
            Err(err) => return Err(discard(fs, &staging, err)),
        },
    };
    // An update replaces only our own copy. Check again what was actually
    // moved aside, in case something replaced it since the first look.
    let may_replace = |moved: &Path| status != "updated" || is_our_install(moved);
    output.warning = swap_into_place(fs, &staging, &dest, backup.as_deref(), &may_replace)?;
    Ok(output)
}

/// The filesystem steps of a swap, so tests can make any one of them fail.
trait SwapFs {
    fn rename(&self, from: &Path, to: &Path) -> std::io::Result<()>;
    fn remove(&self, path: &Path) -> Result<()>;
}

struct RealFs;

impl SwapFs for RealFs {
    fn rename(&self, from: &Path, to: &Path) -> std::io::Result<()> {
        // Renaming a symlink or junction moves the link, never its target.
        std::fs::rename(from, to)
    }

    fn remove(&self, path: &Path) -> Result<()> {
        remove_path(path)
    }
}

/// Moves `staging` to `dest`. When `backup` is given, the existing `dest` is
/// first moved there, put back if the new copy cannot be moved in, and
/// removed once it is. The staging folder never outlives a failed swap.
///
/// Returns a warning when only the final removal of the backup fails: the
/// new copy is in place, so the install itself succeeded.
fn swap_into_place(
    fs: &impl SwapFs,
    staging: &Path,
    dest: &Path,
    backup: Option<&Path>,
    may_replace: &dyn Fn(&Path) -> bool,
) -> Result<Option<String>> {
    if let Some(backup) = backup {
        if let Err(err) = fs.rename(dest, backup) {
            let err =
                anyhow::Error::new(err).context(format!("Could not move aside {}", dest.display()));
            return Err(discard(fs, staging, err));
        }
        if !may_replace(backup) {
            let message = match fs.rename(backup, dest) {
                Ok(()) => format!(
                    "{} changed while installing and is no longer a copy installed by `logchef skills install`; left it in place",
                    dest.display()
                ),
                Err(restore) => format!(
                    "{} changed while installing; could not put it back ({restore}); it is at {}",
                    dest.display(),
                    backup.display()
                ),
            };
            return Err(discard(fs, staging, anyhow::anyhow!(message)));
        }
    }

    if let Err(err) = fs.rename(staging, dest) {
        let mut message = format!("Could not move the new copy to {}: {err}", dest.display());
        if let Some(backup) = backup
            && let Err(restore) = fs.rename(backup, dest)
        {
            message.push_str(&format!(
                ". Could not put the previous copy back either ({restore}); it is at {}",
                backup.display()
            ));
        }
        return Err(discard(fs, staging, anyhow::anyhow!(message)));
    }

    if let Some(backup) = backup
        && let Err(err) = fs.remove(backup)
    {
        return Ok(Some(format!(
            "{} is installed, but the previous copy could not be removed from {}: {err:#}",
            dest.display(),
            backup.display()
        )));
    }
    Ok(None)
}

/// Removes the staging folder after a failure. Keeps the original error and
/// adds the cleanup failure to it, if there is one.
fn discard(fs: &impl SwapFs, staging: &Path, err: anyhow::Error) -> anyhow::Error {
    match fs.remove(staging) {
        Ok(()) => err,
        Err(cleanup) => anyhow::anyhow!(
            "{err:#}. The unfinished copy could not be removed from {}: {cleanup:#}",
            staging.display()
        ),
    }
}

/// A hidden name next to the skill folder that nothing uses yet. Each call
/// returns a new name, so two installs, or a leftover from a crashed one,
/// never collide.
fn unique_sibling(root: &Path, folder: &str, tag: &str) -> Result<PathBuf> {
    static NEXT: AtomicU32 = AtomicU32::new(0);
    let pid = std::process::id();
    let nanos = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|elapsed| elapsed.subsec_nanos())
        .unwrap_or(0);
    loop {
        let n = NEXT.fetch_add(1, Ordering::Relaxed);
        let path = root.join(format!(".{folder}.logchef-{tag}-{pid}-{nanos}-{n}"));
        match std::fs::symlink_metadata(&path) {
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => return Ok(path),
            Err(err) => {
                return Err(err).with_context(|| format!("Could not check {}", path.display()));
            }
            Ok(_) => {}
        }
    }
}

/// Creates an empty staging folder that no other install is using.
fn reserve_staging(root: &Path, folder: &str) -> Result<PathBuf> {
    loop {
        let staging = unique_sibling(root, folder, "new")?;
        match std::fs::create_dir(&staging) {
            Ok(()) => return Ok(staging),
            Err(err) if err.kind() == std::io::ErrorKind::AlreadyExists => continue,
            Err(err) => {
                return Err(err).with_context(|| format!("Could not create {}", staging.display()));
            }
        }
    }
}

/// Writes the embedded skill and its ownership marker into `dest`.
fn write_skill(dir: &Dir<'_>, dest: &Path) -> Result<()> {
    write_embedded(dir, dest)?;
    let marker = Marker {
        installed_by: MARKER_OWNER.to_string(),
        version: env!("CARGO_PKG_VERSION").to_string(),
    };
    std::fs::write(
        dest.join(MARKER_FILE),
        serde_json::to_string_pretty(&marker)? + "\n",
    )?;
    Ok(())
}

/// The skill's `name` from its SKILL.md frontmatter, which agents expect to
/// match the folder name.
fn skill_folder_name(skill: &Skill) -> Result<&'static str> {
    skill
        .dir
        .get_file("SKILL.md")
        .and_then(|file| file.contents_utf8())
        .and_then(frontmatter_name)
        .ok_or_else(|| anyhow::anyhow!("Embedded skill '{}' has no frontmatter name", skill.name))
}

/// The `name:` field of a `---` frontmatter block. Accepts CRLF line endings,
/// which a Windows checkout gives the embedded files, and a leading BOM.
fn frontmatter_name(content: &str) -> Option<&str> {
    let content = content.strip_prefix('\u{feff}').unwrap_or(content);
    let mut lines = content.lines().map(str::trim_end);
    if lines.next()? != "---" {
        return None;
    }
    lines
        .take_while(|line| *line != "---")
        .find_map(|line| line.strip_prefix("name:"))
        .map(str::trim)
        .filter(|name| !name.is_empty())
}

/// A real folder (not a link) holding a marker file (not a link) written by
/// this command. Following a link could let an install replace or delete a
/// folder it never created.
fn is_our_install(dir: &Path) -> bool {
    // Check the folder first: probing the marker through a link would reach
    // into its target, which may be slow or unavailable.
    if !std::fs::symlink_metadata(dir).is_ok_and(|meta| meta.is_dir()) {
        return false;
    }
    let marker = dir.join(MARKER_FILE);
    if !std::fs::symlink_metadata(&marker).is_ok_and(|meta| meta.is_file()) {
        return false;
    }
    std::fs::read_to_string(marker)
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

/// Removes a file, a link (never its target) or a folder, if present.
fn remove_path(path: &Path) -> Result<()> {
    let result = match std::fs::symlink_metadata(path) {
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => return Ok(()),
        Err(err) => Err(err),
        Ok(meta) if meta.file_type().is_symlink() => remove_link(path, &meta),
        Ok(meta) if meta.is_dir() => std::fs::remove_dir_all(path),
        Ok(_) => std::fs::remove_file(path),
    };
    result.with_context(|| format!("Could not remove {}", path.display()))
}

/// Windows removes a directory symlink or a junction with `remove_dir`, and a
/// file symlink with `remove_file`. Neither touches the target.
#[cfg(windows)]
fn remove_link(path: &Path, meta: &std::fs::Metadata) -> std::io::Result<()> {
    use std::os::windows::fs::MetadataExt;
    const FILE_ATTRIBUTE_DIRECTORY: u32 = 0x10;
    if meta.file_attributes() & FILE_ATTRIBUTE_DIRECTORY != 0 {
        std::fs::remove_dir(path)
    } else {
        std::fs::remove_file(path)
    }
}

#[cfg(not(windows))]
fn remove_link(path: &Path, _meta: &std::fs::Metadata) -> std::io::Result<()> {
    std::fs::remove_file(path)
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
                frontmatter_name(content).is_some(),
                "{} has no frontmatter name",
                skill.name
            );
        }
    }

    #[test]
    fn frontmatter_name_reads_lf_crlf_and_bom() {
        let lf = "---\nname: logchef\ndescription: x\n---\nbody\n";
        assert_eq!(frontmatter_name(lf), Some("logchef"));
        let crlf = lf.replace('\n', "\r\n");
        assert_eq!(frontmatter_name(&crlf), Some("logchef"));
        assert_eq!(
            frontmatter_name(&format!("\u{feff}{crlf}")),
            Some("logchef")
        );
        assert_eq!(frontmatter_name("name: logchef\n"), None);
        assert_eq!(
            frontmatter_name("---\ndescription: x\n---\nname: late\n"),
            None
        );
        assert_eq!(frontmatter_name("---\r\nname:   \r\n---\r\n"), None);
    }

    /// Real filesystem operations, except the ones a test marks to fail.
    type RenameRule = Box<dyn Fn(&Path, &Path) -> bool>;
    type RemoveRule = Box<dyn Fn(&Path) -> bool>;

    struct FailingFs {
        fail_rename: RenameRule,
        fail_remove: RemoveRule,
    }

    impl FailingFs {
        fn new() -> Self {
            Self {
                fail_rename: Box::new(|_, _| false),
                fail_remove: Box::new(|_| false),
            }
        }
    }

    impl SwapFs for FailingFs {
        fn rename(&self, from: &Path, to: &Path) -> std::io::Result<()> {
            if (self.fail_rename)(from, to) {
                return Err(std::io::Error::other("injected rename failure"));
            }
            std::fs::rename(from, to)
        }

        fn remove(&self, path: &Path) -> Result<()> {
            if (self.fail_remove)(path) {
                anyhow::bail!("injected remove failure");
            }
            remove_path(path)
        }
    }

    /// A scratch root holding `dest` (the installed copy, `old`), `staging`
    /// (the new copy, `new`) and an unused `backup` name.
    struct Swap {
        root: PathBuf,
        dest: PathBuf,
        staging: PathBuf,
        backup: PathBuf,
    }

    impl Swap {
        fn new(name: &str) -> Self {
            let root = std::env::temp_dir().join(format!(
                "logchef-skills-{name}-{}-{}",
                std::process::id(),
                std::time::SystemTime::now()
                    .duration_since(std::time::UNIX_EPOCH)
                    .unwrap()
                    .as_nanos()
            ));
            let dest = root.join("logchef");
            let staging = root.join(".logchef.new");
            let backup = root.join(".logchef.old");
            std::fs::create_dir_all(&dest).unwrap();
            std::fs::create_dir_all(&staging).unwrap();
            std::fs::write(dest.join("SKILL.md"), "old").unwrap();
            std::fs::write(staging.join("SKILL.md"), "new").unwrap();
            Self {
                root,
                dest,
                staging,
                backup,
            }
        }

        fn run(&self, fs: &FailingFs) -> Result<Option<String>> {
            swap_into_place(fs, &self.staging, &self.dest, Some(&self.backup), &|_| true)
        }

        fn installed(&self) -> String {
            std::fs::read_to_string(self.dest.join("SKILL.md")).unwrap()
        }
    }

    impl Drop for Swap {
        fn drop(&mut self) {
            let _ = std::fs::remove_dir_all(&self.root);
        }
    }

    #[test]
    fn swap_replaces_the_copy_and_removes_the_backup() {
        let swap = Swap::new("swap-ok");
        assert_eq!(swap.run(&FailingFs::new()).unwrap(), None);
        assert_eq!(swap.installed(), "new");
        assert!(!swap.staging.exists());
        assert!(!swap.backup.exists());
    }

    #[test]
    fn failing_to_move_the_old_copy_aside_removes_the_staging_folder() {
        let swap = Swap::new("swap-aside");
        let dest = swap.dest.clone();
        let fs = FailingFs {
            fail_rename: Box::new(move |from, _| from == dest),
            ..FailingFs::new()
        };
        let err = swap.run(&fs).unwrap_err();
        assert!(
            format!("{err:#}").contains("Could not move aside"),
            "{err:#}"
        );
        assert_eq!(swap.installed(), "old");
        assert!(!swap.staging.exists());
        assert!(!swap.backup.exists());
    }

    #[test]
    fn failing_to_move_the_new_copy_in_restores_the_old_one() {
        let swap = Swap::new("swap-restore");
        let staging = swap.staging.clone();
        let fs = FailingFs {
            fail_rename: Box::new(move |from, _| from == staging),
            ..FailingFs::new()
        };
        let err = swap.run(&fs).unwrap_err();
        let message = format!("{err:#}");
        assert!(message.contains("Could not move the new copy"), "{message}");
        assert!(!message.contains("previous copy back"), "{message}");
        assert_eq!(swap.installed(), "old");
        assert!(!swap.staging.exists());
        assert!(!swap.backup.exists());
    }

    #[test]
    fn a_failed_restore_is_reported_with_where_the_old_copy_is() {
        let swap = Swap::new("swap-rollback");
        let dest = swap.dest.clone();
        let fs = FailingFs {
            fail_rename: Box::new(move |from, to| to == dest && from != dest),
            ..FailingFs::new()
        };
        let err = swap.run(&fs).unwrap_err();
        let message = format!("{err:#}");
        assert!(
            message.contains("Could not put the previous copy back"),
            "{message}"
        );
        assert!(
            message.contains(&swap.backup.display().to_string()),
            "{message}"
        );
        assert_eq!(
            std::fs::read_to_string(swap.backup.join("SKILL.md")).unwrap(),
            "old"
        );
        assert!(!swap.staging.exists());
    }

    #[test]
    fn a_staging_folder_that_cannot_be_removed_is_reported() {
        let swap = Swap::new("swap-staging");
        let dest = swap.dest.clone();
        let staging = swap.staging.clone();
        let fs = FailingFs {
            fail_rename: Box::new(move |from, _| from == dest),
            fail_remove: Box::new(move |path| path == staging),
        };
        let message = format!("{:#}", swap.run(&fs).unwrap_err());
        assert!(message.contains("Could not move aside"), "{message}");
        assert!(
            message.contains("unfinished copy could not be removed"),
            "{message}"
        );
    }

    #[test]
    fn a_backup_that_cannot_be_removed_is_a_warning_not_a_failure() {
        let swap = Swap::new("swap-cleanup");
        let backup = swap.backup.clone();
        let fs = FailingFs {
            fail_remove: Box::new(move |path| path == backup),
            ..FailingFs::new()
        };
        let warning = swap.run(&fs).unwrap().expect("a warning");
        assert!(
            warning.contains(&swap.backup.display().to_string()),
            "{warning}"
        );
        assert_eq!(swap.installed(), "new");
        assert!(!swap.staging.exists());
    }

    #[test]
    fn a_failed_fresh_install_leaves_nothing_behind() {
        let swap = Swap::new("install-fresh");
        let root = swap.root.join("skills");
        let fs = FailingFs {
            fail_rename: Box::new(|_, _| true),
            ..FailingFs::new()
        };
        let core = find_skill("core").unwrap();
        assert!(install_skill(&fs, core, &root, false, false).is_err());
        let left: Vec<_> = std::fs::read_dir(&root).unwrap().collect();
        assert!(left.is_empty(), "{left:?}");
    }

    #[test]
    fn unique_sibling_returns_a_new_unused_name_each_call() {
        let swap = Swap::new("unique");
        let first = unique_sibling(&swap.root, "logchef", "old").unwrap();
        std::fs::create_dir(&first).unwrap();
        let second = unique_sibling(&swap.root, "logchef", "old").unwrap();
        assert_ne!(first, second);
        assert!(!second.exists());
    }

    #[test]
    fn unique_sibling_reports_errors_instead_of_retrying_forever() {
        let swap = Swap::new("unique-error");
        // A name past the filesystem limit is an error, not a collision.
        let long = "x".repeat(300);
        assert!(unique_sibling(&swap.root, &long, "old").is_err());
    }

    #[test]
    fn a_copy_replaced_during_the_install_is_put_back_untouched() {
        let swap = Swap::new("swap-changed");
        let err = swap_into_place(
            &FailingFs::new(),
            &swap.staging,
            &swap.dest,
            Some(&swap.backup),
            &|_| false,
        )
        .unwrap_err();
        assert!(
            format!("{err:#}").contains("changed while installing"),
            "{err:#}"
        );
        assert_eq!(swap.installed(), "old");
        assert!(!swap.staging.exists());
        assert!(!swap.backup.exists());
    }

    #[test]
    fn a_linked_marker_or_folder_is_not_ours() {
        let swap = Swap::new("marker-link");
        let ours = swap.root.join("ours");
        write_skill(find_skill("core").unwrap().dir, &ours).unwrap();
        assert!(is_our_install(&ours));

        // A hand-made folder whose marker links to a genuine one.
        let manual = swap.root.join("manual");
        std::fs::create_dir(&manual).unwrap();
        #[cfg(unix)]
        std::os::unix::fs::symlink(ours.join(MARKER_FILE), manual.join(MARKER_FILE)).unwrap();
        #[cfg(windows)]
        std::os::windows::fs::symlink_file(ours.join(MARKER_FILE), manual.join(MARKER_FILE))
            .unwrap();
        assert!(!is_our_install(&manual));

        // A link to a genuine install.
        let link = swap.root.join("link");
        #[cfg(unix)]
        std::os::unix::fs::symlink(&ours, &link).unwrap();
        #[cfg(windows)]
        std::os::windows::fs::symlink_dir(&ours, &link).unwrap();
        assert!(!is_our_install(&link));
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
