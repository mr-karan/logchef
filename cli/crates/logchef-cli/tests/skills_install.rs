//! `logchef skills install`: writes the embedded skills into agent skill
//! directories under an isolated HOME, refreshes its own copies, and leaves
//! folders it did not create alone unless `--force` is given.

#![cfg(unix)]

mod common;

use common::{TestHome, run};
use std::path::Path;
use std::process::Output;

/// Runs `logchef skills install <args>` in `cwd` (the HOME root by default).
fn install(home: &TestHome, args: &[&str], cwd: Option<&Path>) -> Output {
    let mut cmd = home.logchef();
    cmd.args(["skills", "install"]).args(args);
    cmd.current_dir(cwd.unwrap_or(&home.root));
    run(cmd)
}

fn installed_statuses(stdout: &[u8]) -> Vec<(String, String)> {
    let entries: Vec<serde_json::Value> = serde_json::from_slice(stdout).unwrap();
    entries
        .iter()
        .map(|entry| {
            (
                entry["status"].as_str().unwrap().to_string(),
                entry["path"].as_str().unwrap().to_string(),
            )
        })
        .collect()
}

fn assert_core_skill(dir: &Path) {
    let skill = std::fs::read_to_string(dir.join("SKILL.md")).unwrap();
    assert!(skill.starts_with("---\nname: logchef\n"), "{skill}");
    assert!(dir.join("references/logchefql.md").is_file());
    let marker: serde_json::Value =
        serde_json::from_str(&std::fs::read_to_string(dir.join(".logchef-skill.json")).unwrap())
            .unwrap();
    assert_eq!(marker["version"], env!("CARGO_PKG_VERSION"));
}

#[test]
fn installs_every_skill_for_every_agent_by_default() {
    let home = TestHome::new("skills-install-default");
    let out = install(&home, &["--json"], None);
    assert!(
        out.status.success(),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );

    let statuses = installed_statuses(&out.stdout);
    assert_eq!(statuses.len(), 4, "{statuses:?}");
    assert!(statuses.iter().all(|(status, _)| status == "installed"));

    for agent in [".claude", ".agents"] {
        let skills = home.root.join(agent).join("skills");
        assert_core_skill(&skills.join("logchef"));
        assert!(skills.join("logchef-setup/SKILL.md").is_file());
    }
}

#[test]
fn rerunning_refreshes_its_own_copy() {
    let home = TestHome::new("skills-install-refresh");
    let skills = home.root.join(".agents/skills");
    let args = ["core", "--agent", "agents", "--json"];
    assert!(install(&home, &args, None).status.success());

    // A stale file from an older release disappears on refresh.
    std::fs::write(skills.join("logchef/references/old.md"), "stale").unwrap();
    std::fs::write(skills.join("logchef/SKILL.md"), "edited").unwrap();

    let out = install(&home, &args, None);
    assert!(
        out.status.success(),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    assert_eq!(installed_statuses(&out.stdout)[0].0, "updated");
    assert_core_skill(&skills.join("logchef"));
    assert!(!skills.join("logchef/references/old.md").exists());
    assert!(!home.root.join(".claude").exists());

    let leftovers: Vec<_> = std::fs::read_dir(&skills)
        .unwrap()
        .map(|entry| entry.unwrap().file_name())
        .collect();
    assert_eq!(leftovers, ["logchef"], "staging folders left behind");
}

#[test]
fn refuses_a_folder_it_did_not_create_unless_forced() {
    let home = TestHome::new("skills-install-foreign");
    let foreign = home.root.join(".agents/skills/logchef");
    std::fs::create_dir_all(&foreign).unwrap();
    std::fs::write(foreign.join("SKILL.md"), "mine").unwrap();
    let args = ["core", "--agent", "agents"];

    let out = install(&home, &args, None);
    assert!(!out.status.success());
    let stderr = String::from_utf8_lossy(&out.stderr);
    assert!(stderr.contains("--force"), "{stderr}");
    assert_eq!(
        std::fs::read_to_string(foreign.join("SKILL.md")).unwrap(),
        "mine"
    );

    let out = install(&home, &[&args[..], &["--force", "--json"]].concat(), None);
    assert!(
        out.status.success(),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    assert_eq!(installed_statuses(&out.stdout)[0].0, "replaced");
    assert_core_skill(&foreign);
}

#[test]
fn replacing_a_symlink_never_touches_its_target() {
    let home = TestHome::new("skills-install-symlink");
    let target = home.root.join("checkout/logchef");
    std::fs::create_dir_all(&target).unwrap();
    std::fs::write(target.join("SKILL.md"), "from a checkout").unwrap();
    let skills = home.root.join(".claude/skills");
    std::fs::create_dir_all(&skills).unwrap();
    std::os::unix::fs::symlink(&target, skills.join("logchef")).unwrap();
    let args = ["core", "--agent", "claude"];

    assert!(!install(&home, &args, None).status.success());

    let out = install(&home, &[&args[..], &["--force"]].concat(), None);
    assert!(
        out.status.success(),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    assert!(!skills.join("logchef").is_symlink());
    assert_core_skill(&skills.join("logchef"));
    assert_eq!(
        std::fs::read_to_string(target.join("SKILL.md")).unwrap(),
        "from a checkout"
    );
}

#[test]
fn dir_and_project_choose_the_destination() {
    let home = TestHome::new("skills-install-dest");
    let custom = home.root.join("custom/skills");
    let out = install(&home, &["setup", "--dir", custom.to_str().unwrap()], None);
    assert!(
        out.status.success(),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    assert!(custom.join("logchef-setup/SKILL.md").is_file());
    assert!(!custom.join("logchef").exists());

    let project = home.root.join("repo");
    std::fs::create_dir_all(&project).unwrap();
    let out = install(
        &home,
        &["core", "--project", "--agent", "claude"],
        Some(&project),
    );
    assert!(
        out.status.success(),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    assert_core_skill(&project.join(".claude/skills/logchef"));
    assert!(!home.root.join(".claude").exists());
}

#[test]
fn unknown_skill_installs_nothing() {
    let home = TestHome::new("skills-install-unknown");
    let out = install(&home, &["nope"], None);
    assert!(!out.status.success());
    assert!(String::from_utf8_lossy(&out.stderr).contains("Valid skills: core, setup"));
    assert!(!home.root.join(".claude").exists());
    assert!(!home.root.join(".agents").exists());
}
