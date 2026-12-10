//! `logchef skills install`: writes the embedded skills into agent skill
//! directories, refreshes its own copies, leaves folders and links it did not
//! create alone unless `--force` is given, and with `--dry-run` writes
//! nothing. Runs on Unix and Windows; the Windows CI job covers directory
//! symlinks and junctions.

use std::path::{Path, PathBuf};
use std::process::{Command, Output};
use std::sync::atomic::{AtomicU64, Ordering};

/// A scratch folder used as HOME and as the working directory.
struct Home {
    root: PathBuf,
}

impl Home {
    fn new(name: &str) -> Self {
        static NEXT: AtomicU64 = AtomicU64::new(0);
        let base = Path::new(env!("CARGO_TARGET_TMPDIR"));
        let pid = std::process::id();
        loop {
            let id = NEXT.fetch_add(1, Ordering::Relaxed);
            let root = base.join(format!("{name}-{pid}-{id}"));
            match std::fs::create_dir(&root) {
                Ok(()) => return Self { root },
                Err(err) if err.kind() == std::io::ErrorKind::AlreadyExists => {}
                Err(err) => panic!("could not create {}: {err}", root.display()),
            }
        }
    }

    /// Runs `logchef skills install <args>` in `cwd` (the scratch root by
    /// default). On Unix the environment holds only HOME, so the default
    /// destinations land in the scratch root. Windows reads the home folder
    /// from the system, not the environment, so tests there pass `--dir` or
    /// `--project` instead.
    fn install(&self, args: &[&str], cwd: Option<&Path>) -> Output {
        let mut cmd = Command::new(env!("CARGO_BIN_EXE_logchef"));
        #[cfg(unix)]
        cmd.env_clear();
        cmd.env("HOME", &self.root)
            .env("LOGCHEF_NO_UPDATE_CHECK", "1")
            .args(["skills", "install"])
            .args(args)
            .current_dir(cwd.unwrap_or(&self.root));
        cmd.output().expect("run logchef")
    }

    fn dir(&self, rel: &str) -> PathBuf {
        self.root.join(rel)
    }
}

impl Drop for Home {
    fn drop(&mut self) {
        // `remove_dir_all` removes links without following them.
        let _ = std::fs::remove_dir_all(&self.root);
    }
}

/// A directory link: a symlink on Unix, a junction on Windows (which needs
/// no extra privilege).
fn link_dir(target: &Path, link: &Path) {
    #[cfg(unix)]
    std::os::unix::fs::symlink(target, link).unwrap();
    #[cfg(windows)]
    {
        let status = Command::new("cmd")
            .arg("/C")
            .arg("mklink")
            .arg("/J")
            .arg(link)
            .arg(target)
            .status()
            .expect("run mklink");
        assert!(status.success(), "mklink /J failed");
    }
}

fn ok(out: &Output) {
    assert!(
        out.status.success(),
        "stdout: {}\nstderr: {}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );
}

fn stderr(out: &Output) -> String {
    String::from_utf8_lossy(&out.stderr).into_owned()
}

fn statuses(out: &Output) -> Vec<(String, bool)> {
    let entries: Vec<serde_json::Value> = serde_json::from_slice(&out.stdout).unwrap();
    entries
        .iter()
        .map(|entry| {
            (
                entry["status"].as_str().unwrap().to_string(),
                entry["dry_run"].as_bool().unwrap_or(false),
            )
        })
        .collect()
}

/// The core skill, written by this CLI version. Line endings follow the
/// checkout, so a Windows build installs CRLF files.
fn assert_core_skill(dir: &Path) {
    let skill = std::fs::read_to_string(dir.join("SKILL.md")).unwrap();
    let mut lines = skill.lines().map(str::trim_end);
    assert_eq!(lines.next(), Some("---"), "{skill}");
    assert_eq!(lines.next(), Some("name: logchef"), "{skill}");
    assert!(dir.join("references").join("logchefql.md").is_file());
    let marker: serde_json::Value =
        serde_json::from_str(&std::fs::read_to_string(dir.join(".logchef-skill.json")).unwrap())
            .unwrap();
    assert_eq!(marker["version"], env!("CARGO_PKG_VERSION"));
}

fn entries(dir: &Path) -> Vec<String> {
    let mut names: Vec<String> = std::fs::read_dir(dir)
        .unwrap()
        .map(|entry| entry.unwrap().file_name().to_string_lossy().into_owned())
        .collect();
    names.sort();
    names
}

#[cfg(unix)]
#[test]
fn installs_every_skill_for_every_agent_by_default() {
    let home = Home::new("skills-install-default");
    let out = home.install(&["--json"], None);
    ok(&out);
    let statuses = statuses(&out);
    assert_eq!(statuses.len(), 4, "{statuses:?}");
    assert!(statuses.iter().all(|(status, _)| status == "installed"));
    for agent in [".claude", ".agents"] {
        let skills = home.root.join(agent).join("skills");
        assert_core_skill(&skills.join("logchef"));
        assert!(skills.join("logchef-setup").join("SKILL.md").is_file());
    }
}

#[test]
fn rerunning_refreshes_its_own_copy() {
    let home = Home::new("skills-install-refresh");
    let skills = home.dir("skills");
    let dir = skills.to_str().unwrap();
    ok(&home.install(&["core", "--dir", dir], None));

    // A stale file from an older release disappears on refresh.
    let core = skills.join("logchef");
    std::fs::write(core.join("references").join("old.md"), "stale").unwrap();
    std::fs::write(core.join("SKILL.md"), "edited").unwrap();

    let out = home.install(&["core", "--dir", dir, "--json"], None);
    ok(&out);
    assert_eq!(statuses(&out), [("updated".to_string(), false)]);
    assert_core_skill(&core);
    assert!(!core.join("references").join("old.md").exists());
    assert_eq!(
        entries(&skills),
        ["logchef"],
        "staging or backup left behind"
    );
}

#[test]
fn refuses_a_folder_it_did_not_create_unless_forced() {
    let home = Home::new("skills-install-foreign");
    let skills = home.dir("skills");
    let dir = skills.to_str().unwrap();
    let foreign = skills.join("logchef");
    std::fs::create_dir_all(&foreign).unwrap();
    std::fs::write(foreign.join("SKILL.md"), "mine").unwrap();

    let out = home.install(&["core", "--dir", dir], None);
    assert!(!out.status.success());
    assert!(stderr(&out).contains("--force"), "{}", stderr(&out));
    assert_eq!(
        std::fs::read_to_string(foreign.join("SKILL.md")).unwrap(),
        "mine"
    );

    let out = home.install(&["core", "--dir", dir, "--force", "--json"], None);
    ok(&out);
    assert_eq!(statuses(&out), [("replaced".to_string(), false)]);
    assert_core_skill(&foreign);
    assert_eq!(entries(&skills), ["logchef"]);
}

#[test]
fn dir_and_project_choose_the_destination() {
    let home = Home::new("skills-install-dest");
    let custom = home.dir("custom").join("skills");
    ok(&home.install(&["setup", "--dir", custom.to_str().unwrap()], None));
    assert!(custom.join("logchef-setup").join("SKILL.md").is_file());
    assert!(!custom.join("logchef").exists());

    let project = home.dir("repo");
    std::fs::create_dir_all(&project).unwrap();
    ok(&home.install(&["core", "--project", "--agent", "claude"], Some(&project)));
    assert_core_skill(&project.join(".claude").join("skills").join("logchef"));
    assert!(!project.join(".agents").exists());
    assert!(!home.dir(".claude").exists());
}

#[test]
fn project_refuses_a_linked_folder_that_leads_outside_the_repository() {
    let home = Home::new("skills-install-project-link");
    // A shared skills folder elsewhere, holding an install of ours with a
    // local edit, and a repository whose `.agents` links to it.
    let shared = home.dir("shared");
    let shared_skills = shared.join("skills");
    ok(&home.install(&["core", "--dir", shared_skills.to_str().unwrap()], None));
    let edited = shared_skills.join("logchef").join("SKILL.md");
    std::fs::write(&edited, "local edit").unwrap();
    let repo = home.dir("repo");
    std::fs::create_dir_all(&repo).unwrap();
    link_dir(&shared, &repo.join(".agents"));

    let args = ["core", "--project", "--agent", "agents"];
    let out = home.install(&args, Some(&repo));
    assert!(!out.status.success(), "wrote outside the repository");
    assert!(stderr(&out).contains("outside"), "{}", stderr(&out));
    assert_eq!(std::fs::read_to_string(&edited).unwrap(), "local edit");

    // A dry run refuses too, and --force installs through the link.
    let out = home.install(&[&args[..], &["--dry-run"]].concat(), Some(&repo));
    assert!(!out.status.success());
    ok(&home.install(&[&args[..], &["--force"]].concat(), Some(&repo)));
    assert_core_skill(&shared_skills.join("logchef"));
}

#[test]
fn an_empty_dir_is_rejected() {
    let home = Home::new("skills-install-empty-dir");
    for args in [&["--dir", ""][..], &["--dir="][..]] {
        let out = home.install(args, None);
        assert!(!out.status.success(), "{args:?} was accepted");
        assert!(stderr(&out).contains("--dir"), "{}", stderr(&out));
        assert!(entries(&home.root).is_empty(), "{:?}", entries(&home.root));
    }
}

#[test]
fn unknown_skill_installs_nothing() {
    let home = Home::new("skills-install-unknown");
    let out = home.install(&["nope", "--project"], None);
    assert!(!out.status.success());
    assert!(stderr(&out).contains("Valid skills: core, setup"));
    assert!(entries(&home.root).is_empty());
}

#[test]
fn dry_run_reports_each_case_and_writes_nothing() {
    let home = Home::new("skills-install-dry-run");
    let skills = home.dir("skills");
    let dir = skills.to_str().unwrap();

    // Nothing installed yet: it would install, and creates no folder.
    let out = home.install(&["--dir", dir, "--dry-run"], None);
    ok(&out);
    let stdout = String::from_utf8_lossy(&out.stdout);
    assert!(stdout.contains("would install"), "{stdout}");
    assert!(!skills.exists());

    // Our own copy: it would update, and leaves the copy as it is.
    ok(&home.install(&["core", "--dir", dir], None));
    std::fs::write(skills.join("logchef").join("SKILL.md"), "edited").unwrap();
    let out = home.install(&["core", "--dir", dir, "--dry-run", "--json"], None);
    ok(&out);
    assert_eq!(statuses(&out), [("updated".to_string(), true)]);
    assert_eq!(
        std::fs::read_to_string(skills.join("logchef").join("SKILL.md")).unwrap(),
        "edited"
    );

    // A folder it did not create: fails without --force, as a real run
    // would, and reports a replace with it. Neither writes anything.
    let foreign = skills.join("logchef-setup");
    std::fs::create_dir_all(&foreign).unwrap();
    std::fs::write(foreign.join("SKILL.md"), "mine").unwrap();
    let out = home.install(&["setup", "--dir", dir, "--dry-run"], None);
    assert!(!out.status.success());
    assert!(stderr(&out).contains("--force"), "{}", stderr(&out));
    let out = home.install(
        &["setup", "--dir", dir, "--dry-run", "--force", "--json"],
        None,
    );
    ok(&out);
    assert_eq!(statuses(&out), [("replaced".to_string(), true)]);
    assert_eq!(
        std::fs::read_to_string(foreign.join("SKILL.md")).unwrap(),
        "mine"
    );
    assert_eq!(entries(&skills), ["logchef", "logchef-setup"]);
}

/// A link at the skill's path: refused without `--force`, even when it points
/// at a copy this command installed, and replaced by a real folder with it.
/// The link's target is never changed.
fn check_link_is_replaced_not_followed(home: &Home, make_link: impl Fn(&Path, &Path)) {
    let skills = home.dir("skills");
    let dir = skills.to_str().unwrap();
    std::fs::create_dir_all(&skills).unwrap();

    // The target is an install of ours elsewhere, so its marker is valid.
    let target_root = home.dir("checkout");
    ok(&home.install(&["core", "--dir", target_root.to_str().unwrap()], None));
    let target = target_root.join("logchef");
    std::fs::write(target.join("SKILL.md"), "from a checkout").unwrap();
    make_link(&target, &skills.join("logchef"));

    let out = home.install(&["core", "--dir", dir], None);
    assert!(!out.status.success(), "a link was treated as ours");
    assert!(stderr(&out).contains("--force"), "{}", stderr(&out));

    let out = home.install(&["core", "--dir", dir, "--force", "--json"], None);
    ok(&out);
    assert_eq!(statuses(&out), [("replaced".to_string(), false)]);
    let installed = skills.join("logchef");
    assert!(!installed.is_symlink());
    assert_core_skill(&installed);
    assert_eq!(
        std::fs::read_to_string(target.join("SKILL.md")).unwrap(),
        "from a checkout"
    );
    assert_eq!(entries(&skills), ["logchef"]);
}

#[cfg(unix)]
#[test]
fn replacing_a_symlink_never_touches_its_target() {
    let home = Home::new("skills-install-symlink");
    check_link_is_replaced_not_followed(&home, |target, link| {
        std::os::unix::fs::symlink(target, link).unwrap();
    });
}

#[cfg(windows)]
#[test]
fn replacing_a_directory_symlink_never_touches_its_target() {
    let home = Home::new("skills-install-symlink-dir");
    check_link_is_replaced_not_followed(&home, |target, link| {
        std::os::windows::fs::symlink_dir(target, link)
            .expect("create a directory symlink (needs admin or Developer Mode)");
    });
}

#[cfg(windows)]
#[test]
fn replacing_a_junction_never_touches_its_target() {
    let home = Home::new("skills-install-junction");
    check_link_is_replaced_not_followed(&home, |target, link| {
        link_dir(target, link);
        let meta = std::fs::symlink_metadata(link).unwrap();
        assert!(meta.file_type().is_symlink(), "a junction reads as a link");
    });
}
