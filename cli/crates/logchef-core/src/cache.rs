use directories::ProjectDirs;
use serde::{Deserialize, Serialize};
use std::collections::{HashMap, HashSet};
use std::fs;
use std::path::{Path, PathBuf};
use std::time::{SystemTime, UNIX_EPOCH};

const CACHE_TTL_SECS: u64 = 600; // 10 minutes
const CACHE_VERSION: u32 = 2;

#[derive(Debug, Serialize, Deserialize)]
struct CacheData {
    version: u32,
    #[serde(default)]
    teams: HashMap<String, i64>,
    #[serde(default)]
    teams_updated_at: u64,
    #[serde(default)]
    sources_by_team: HashMap<i64, SourceCache>,
}

impl Default for CacheData {
    fn default() -> Self {
        Self {
            version: CACHE_VERSION,
            teams: HashMap::new(),
            teams_updated_at: 0,
            sources_by_team: HashMap::new(),
        }
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
struct SourceCache {
    sources: HashMap<String, i64>,
    #[serde(default)]
    updated_at: u64,
}

fn now_secs() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs()
}

fn is_expired(updated_at: u64) -> bool {
    updated_at == 0 || now_secs().saturating_sub(updated_at) > CACHE_TTL_SECS
}

pub struct Cache {
    path: PathBuf,
    data: CacheData,
    persist: bool,
}

impl Cache {
    pub fn new(server_url: &str) -> Self {
        let path = Self::cache_path(server_url);
        let data = Self::load_from_disk(&path).unwrap_or_default();
        Self {
            path,
            data,
            persist: true,
        }
    }

    /// Reads any existing cache without creating directories or writing files.
    pub fn read_only(server_url: &str) -> Self {
        let path = Self::cache_path(server_url);
        let data = Self::load_from_disk(&path).unwrap_or_default();
        Self {
            path,
            data,
            persist: false,
        }
    }

    fn cache_path(server_url: &str) -> PathBuf {
        let cache_dir = ProjectDirs::from("", "", "logchef")
            .map(|dirs| dirs.cache_dir().to_path_buf())
            .unwrap_or_else(|| std::env::temp_dir().join("logchef"));

        let safe_name: String = server_url.replace("://", "_").replace(['/', ':', '.'], "_");
        cache_dir.join(format!("resolve_{}.json", safe_name))
    }

    fn load_from_disk(path: &Path) -> Option<CacheData> {
        let content = fs::read_to_string(path).ok()?;
        let data: CacheData = serde_json::from_str(&content).ok()?;
        (data.version == CACHE_VERSION).then_some(data)
    }

    fn save_to_disk(&self) {
        if !self.persist {
            return;
        }
        if let Some(parent) = self.path.parent() {
            fs::create_dir_all(parent).ok();
        }
        if let Ok(content) = serde_json::to_string_pretty(&self.data) {
            fs::write(&self.path, content).ok();
        }
    }

    pub fn get_team_id(&self, name: &str) -> Option<i64> {
        if is_expired(self.data.teams_updated_at) {
            return None;
        }
        let mut matches = self
            .data
            .teams
            .iter()
            .filter(|(k, _)| k.eq_ignore_ascii_case(name))
            .map(|(_, id)| *id);
        let first = matches.next()?;
        if matches.next().is_some() {
            return None;
        }
        Some(first)
    }

    pub fn get_source_id(&self, team_id: i64, source_name: &str) -> Option<i64> {
        let team = self.data.sources_by_team.get(&team_id)?;
        if is_expired(team.updated_at) {
            return None;
        }
        let mut matches = team
            .sources
            .iter()
            .filter(|(k, _)| k.eq_ignore_ascii_case(source_name))
            .map(|(_, id)| *id);
        let first = matches.next()?;
        if matches.next().is_some() {
            return None;
        }
        Some(first)
    }

    pub fn set_teams(&mut self, teams: &[(String, i64)]) {
        self.data.teams = unique_case_insensitive_entries(teams);
        self.data.teams_updated_at = now_secs();
        let live_ids: HashSet<i64> = teams.iter().map(|(_, id)| *id).collect();
        self.data
            .sources_by_team
            .retain(|id, entry| live_ids.contains(id) && !is_expired(entry.updated_at));
        self.save_to_disk();
    }

    pub fn set_sources(&mut self, team_id: i64, sources: &[(String, i64)]) {
        if is_expired(self.data.teams_updated_at) {
            self.data.teams.clear();
            self.data.teams_updated_at = 0;
        }
        self.data
            .sources_by_team
            .retain(|id, entry| *id != team_id && !is_expired(entry.updated_at));
        self.data.sources_by_team.insert(
            team_id,
            SourceCache {
                sources: unique_case_insensitive_entries(sources),
                updated_at: now_secs(),
            },
        );
        self.save_to_disk();
    }

    pub fn clear(&mut self) {
        self.data = CacheData::default();
        fs::remove_file(&self.path).ok();
    }
}

/// Retains only entries whose ASCII-lowercased key maps to a single distinct ID.
/// Colliding names or shared target-ref aliases are omitted so lookups fall
/// through to the live API and never silently return an arbitrary cached match.
fn unique_case_insensitive_entries(entries: &[(String, i64)]) -> HashMap<String, i64> {
    let mut seen: HashMap<String, Option<(String, i64)>> = HashMap::new();
    for (name, id) in entries {
        let lower = name.to_ascii_lowercase();
        seen.entry(lower)
            .and_modify(|slot| {
                if let Some((_, existing_id)) = slot
                    && *existing_id != *id
                {
                    *slot = None;
                }
            })
            .or_insert_with(|| Some((name.clone(), *id)));
    }
    seen.into_values().flatten().collect()
}

/// Controls how a positional identifier argument is parsed into an ID or name.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub enum IdentifierMode {
    /// All ASCII digits parse as an integer ID; anything else is a name.
    #[default]
    Auto,
    /// Force numeric ID parsing (`--id`); rejects non-numeric or non-positive input.
    Id,
    /// Force exact name lookup (`--name`), even when the name is all ASCII digits
    /// such as `"404"`.
    Name,
}

pub fn parse_identifier(input: &str) -> Identifier {
    if !input.is_empty()
        && input.chars().all(|c| c.is_ascii_digit())
        && let Ok(id) = input.parse::<i64>()
    {
        return Identifier::Id(id);
    }
    Identifier::Name(input.to_string())
}

pub fn parse_identifier_with_mode(
    input: &str,
    mode: IdentifierMode,
) -> crate::error::Result<Identifier> {
    match mode {
        IdentifierMode::Auto => Ok(parse_identifier(input)),
        IdentifierMode::Name => Ok(Identifier::Name(input.to_string())),
        IdentifierMode::Id => {
            if !input.is_empty()
                && input.chars().all(|c| c.is_ascii_digit())
                && let Ok(id) = input.parse::<i64>()
                && id > 0
            {
                Ok(Identifier::Id(id))
            } else {
                Err(crate::error::Error::invalid_input(format!(
                    "Invalid numeric ID '{input}' (expected a positive integer with --id)"
                )))
            }
        }
    }
}

/// Selects the sole match from `matches`, or the only one spelled exactly like
/// `name`. Returns a structured `NotFound` (exit 5 under v2) for zero matches
/// or `AmbiguousIdentifier` (exit 6 under v2, listing `{id, name}` candidates)
/// for multiple matches.
pub fn resolve_unique_name<T>(
    resource: &str,
    name: &str,
    matches: &[&T],
    id_of: impl Fn(&T) -> i64,
    name_of: impl Fn(&T) -> String,
) -> crate::error::Result<i64> {
    match matches {
        [one] => Ok(id_of(one)),
        [] => Err(crate::error::Error::not_found(format!(
            "{resource} '{name}' not found"
        ))),
        many => {
            let mut exact = many.iter().filter(|item| name_of(item) == name);
            if let (Some(one), None) = (exact.next(), exact.next()) {
                return Ok(id_of(one));
            }
            let candidates: Vec<crate::error::IdentifierCandidate> = many
                .iter()
                .map(|item| crate::error::IdentifierCandidate {
                    id: id_of(item),
                    name: name_of(item),
                })
                .collect();
            let list = candidates
                .iter()
                .map(|c| format!("{} ({})", c.id, c.name))
                .collect::<Vec<_>>()
                .join(", ");
            Err(crate::error::Error::ambiguous_identifier(
                candidates,
                format!(
                    "{resource} name '{name}' is ambiguous ({} matches): {list}. Pass the numeric ID instead.",
                    many.len()
                ),
            ))
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Identifier {
    Id(i64),
    Name(String),
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::error::{Error, IdentifierCandidate};

    #[test]
    fn parse_identifier_handles_auto_id_and_name_modes() {
        assert_eq!(parse_identifier("42"), Identifier::Id(42));
        assert_eq!(
            parse_identifier("app-logs"),
            Identifier::Name("app-logs".into())
        );
        assert_eq!(parse_identifier(""), Identifier::Name(String::new()));

        assert_eq!(
            parse_identifier_with_mode("404", IdentifierMode::Auto).unwrap(),
            Identifier::Id(404)
        );
        assert_eq!(
            parse_identifier_with_mode("404", IdentifierMode::Name).unwrap(),
            Identifier::Name("404".into())
        );
        assert_eq!(
            parse_identifier_with_mode("404", IdentifierMode::Id).unwrap(),
            Identifier::Id(404)
        );

        for bad in ["", "0", "-5", "abc", "42a"] {
            let err = parse_identifier_with_mode(bad, IdentifierMode::Id).unwrap_err();
            assert!(matches!(err, Error::InvalidInput(_)), "{bad}: {err:?}");
        }
    }

    #[test]
    fn resolve_unique_name_distinguishes_zero_one_and_many() {
        let items = vec![
            (1, "404".to_string()),
            (2, "404".to_string()),
            (3, "unique".to_string()),
        ];
        let refs: Vec<&_> = items.iter().collect();

        assert_eq!(
            resolve_unique_name("Alert", "unique", &[refs[2]], |i| i.0, |i| i.1.clone()).unwrap(),
            3
        );

        let missing = resolve_unique_name(
            "Alert",
            "missing",
            &[] as &[&&(i64, String)],
            |i| i.0,
            |i| i.1.clone(),
        )
        .unwrap_err();
        assert!(matches!(missing, Error::NotFound { .. }), "{missing:?}");

        let ambiguous = resolve_unique_name(
            "Alert",
            "404",
            &[refs[0], refs[1]],
            |i| i.0,
            |i| i.1.clone(),
        )
        .unwrap_err();
        match ambiguous {
            Error::AmbiguousIdentifier {
                candidates,
                message,
                ..
            } => {
                assert_eq!(
                    candidates,
                    vec![
                        IdentifierCandidate {
                            id: 1,
                            name: "404".into()
                        },
                        IdentifierCandidate {
                            id: 2,
                            name: "404".into()
                        },
                    ]
                );
                assert!(message.contains("1 (404)"), "{message}");
                assert!(message.contains("2 (404)"), "{message}");
                assert!(
                    message.contains("Pass the numeric ID instead."),
                    "{message}"
                );
            }
            other => panic!("expected AmbiguousIdentifier, got {other:?}"),
        }
    }

    #[test]
    fn cache_omits_ambiguous_names_and_rejects_case_colliding_keys() {
        let mut cache = Cache {
            path: PathBuf::new(),
            data: CacheData::default(),
            persist: false,
        };
        cache.set_teams(&[
            ("Prod".into(), 1),
            ("prod".into(), 2),
            ("staging".into(), 3),
        ]);
        assert_eq!(cache.get_team_id("staging"), Some(3));
        assert_eq!(cache.get_team_id("prod"), None);
        assert_eq!(cache.get_team_id("Prod"), None);

        cache.set_sources(
            3,
            &[
                ("app-a".into(), 10),
                ("app-b".into(), 20),
                ("logs.shared".into(), 10),
                ("logs.shared".into(), 20),
                ("App".into(), 30),
                ("app".into(), 31),
            ],
        );
        assert_eq!(cache.get_source_id(3, "app-a"), Some(10));
        assert_eq!(cache.get_source_id(3, "app-b"), Some(20));
        assert_eq!(cache.get_source_id(3, "logs.shared"), None);
        assert_eq!(cache.get_source_id(3, "app"), None);

        // Even if a cache file on disk has two case-colliding keys,
        // get_team_id and get_source_id return None rather than an arbitrary match.
        cache.data.teams.insert("Dup".into(), 4);
        cache.data.teams.insert("dup".into(), 5);
        cache.data.teams_updated_at = now_secs();
        cache.data.sources_by_team.insert(
            4,
            SourceCache {
                sources: HashMap::from([("Src".into(), 40), ("src".into(), 41)]),
                updated_at: now_secs(),
            },
        );
        assert_eq!(cache.get_team_id("dup"), None);
        assert_eq!(cache.get_source_id(4, "src"), None);
    }

    #[test]
    fn legacy_unversioned_and_wrong_version_cache_files_are_ignored() {
        let dir =
            std::env::temp_dir().join(format!("logchef-cache-version-test-{}", std::process::id()));
        let _ = fs::create_dir_all(&dir);
        let path = dir.join("resolve_legacy.json");
        let now = now_secs();

        // Pre-upgrade 0.5.0 format (no `version` field, collapsed/stale keys) must be ignored.
        let legacy_json = serde_json::json!({
            "teams": {
                "prod": {
                    "id": 1,
                    "sources": {
                        "logs.shared": 20,
                        "old-source": 10
                    }
                }
            },
            "updated_at": now
        });
        fs::write(&path, legacy_json.to_string()).unwrap();
        assert!(Cache::load_from_disk(&path).is_none());

        // Older or newer explicit schema versions are also ignored.
        for bad_version in [0u32, 1, CACHE_VERSION + 1] {
            let wrong = serde_json::json!({
                "version": bad_version,
                "teams": {"prod": 1},
                "teams_updated_at": now,
                "sources_by_team": {}
            });
            fs::write(&path, wrong.to_string()).unwrap();
            assert!(
                Cache::load_from_disk(&path).is_none(),
                "version {bad_version} should be rejected"
            );
        }

        // Saving writes CACHE_VERSION and reloads cleanly.
        let mut cache = Cache {
            path: path.clone(),
            data: CacheData::default(),
            persist: true,
        };
        cache.set_teams(&[("staging".into(), 3)]);
        cache.set_sources(3, &[("app".into(), 30)]);

        let saved: serde_json::Value =
            serde_json::from_str(&fs::read_to_string(&path).unwrap()).unwrap();
        assert_eq!(saved["version"], CACHE_VERSION);

        let reloaded = Cache {
            path: path.clone(),
            data: Cache::load_from_disk(&path).expect("v2 cache loads"),
            persist: false,
        };
        assert_eq!(reloaded.get_team_id("staging"), Some(3));
        assert_eq!(reloaded.get_source_id(3, "app"), Some(30));

        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn refreshing_sources_or_teams_does_not_resurrect_expired_entries() {
        let mut cache = Cache {
            path: PathBuf::new(),
            data: CacheData::default(),
            persist: false,
        };
        let expired = now_secs().saturating_sub(CACHE_TTL_SECS + 60);

        cache.data.teams.insert("old-team".into(), 1);
        cache.data.teams_updated_at = expired;
        cache.set_sources(1, &[("app".into(), 10)]);
        assert_eq!(cache.get_team_id("old-team"), None);
        assert_eq!(cache.get_source_id(1, "app"), Some(10));
        // Synthetic team ID keys no longer exist in `teams`.
        assert_eq!(cache.get_team_id("id:1"), None);

        cache.data.sources_by_team.insert(
            1,
            SourceCache {
                sources: HashMap::from([("old-src".into(), 10)]),
                updated_at: expired,
            },
        );
        cache.set_teams(&[("new-team".into(), 1)]);
        assert_eq!(cache.get_team_id("new-team"), Some(1));
        assert_eq!(cache.get_source_id(1, "old-src"), None);
    }
}
