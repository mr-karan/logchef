use directories::ProjectDirs;
use serde::{Deserialize, Serialize};
use std::collections::HashMap;
use std::fs;
use std::path::PathBuf;
use std::time::{SystemTime, UNIX_EPOCH};

const CACHE_TTL_SECS: u64 = 600; // 10 minutes

#[derive(Debug, Default, Serialize, Deserialize)]
struct CacheData {
    teams: HashMap<String, TeamCache>,
    #[serde(default)]
    updated_at: u64,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
struct TeamCache {
    id: i64,
    sources: HashMap<String, i64>,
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

    fn load_from_disk(path: &PathBuf) -> Option<CacheData> {
        let content = fs::read_to_string(path).ok()?;
        serde_json::from_str(&content).ok()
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

    fn is_expired(&self) -> bool {
        let now = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap_or_default()
            .as_secs();
        now.saturating_sub(self.data.updated_at) > CACHE_TTL_SECS
    }

    fn touch(&mut self) {
        self.data.updated_at = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap_or_default()
            .as_secs();
    }

    pub fn get_team_id(&self, name: &str) -> Option<i64> {
        if self.is_expired() {
            return None;
        }
        let mut matches = self
            .data
            .teams
            .iter()
            .filter(|(k, _)| k.eq_ignore_ascii_case(name))
            .map(|(_, t)| t.id);
        let first = matches.next()?;
        if matches.next().is_some() {
            return None;
        }
        Some(first)
    }

    pub fn get_source_id(&self, team_id: i64, source_name: &str) -> Option<i64> {
        if self.is_expired() {
            return None;
        }
        let team = self.data.teams.values().find(|t| t.id == team_id)?;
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
        let mut existing_sources: HashMap<i64, HashMap<String, i64>> = self
            .data
            .teams
            .drain()
            .map(|(_, t)| (t.id, t.sources))
            .collect();
        let unique = unique_case_insensitive_entries(teams);
        let mut cached_ids = std::collections::HashSet::new();
        for (name, id) in unique {
            let sources = existing_sources.remove(&id).unwrap_or_default();
            cached_ids.insert(id);
            self.data.teams.insert(name, TeamCache { id, sources });
        }
        // Keep cached sources for teams whose names were ambiguous (not stored
        // by name) so source lookups by numeric team ID still hit the cache.
        for (_, id) in teams {
            if !cached_ids.contains(id)
                && let Some(sources) = existing_sources.remove(id)
                && !sources.is_empty()
            {
                self.data
                    .teams
                    .insert(format!("id:{id}"), TeamCache { id: *id, sources });
            }
        }
        self.touch();
        self.save_to_disk();
    }

    pub fn set_sources(&mut self, team_id: i64, sources: &[(String, i64)]) {
        let clean = unique_case_insensitive_entries(sources);
        if let Some(team) = self.data.teams.values_mut().find(|t| t.id == team_id) {
            team.sources = clean;
            self.touch();
            self.save_to_disk();
            return;
        }

        let key = format!("id:{}", team_id);
        let team = self.data.teams.entry(key).or_insert_with(|| TeamCache {
            id: team_id,
            sources: HashMap::new(),
        });
        team.sources = clean;
        self.touch();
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

/// Selects the sole match from `matches`, returning a structured `NotFound`
/// (exit 5 under v2) for zero matches or `AmbiguousIdentifier` (exit 6 under
/// v2, listing `{id, name}` candidates) for multiple matches.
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

        // Even if a pre-existing cache file on disk has two case-colliding keys,
        // get_team_id and get_source_id return None rather than an arbitrary match.
        cache.data.teams.insert(
            "Dup".into(),
            TeamCache {
                id: 4,
                sources: HashMap::from([("Src".into(), 40), ("src".into(), 41)]),
            },
        );
        cache.data.teams.insert(
            "dup".into(),
            TeamCache {
                id: 5,
                sources: HashMap::new(),
            },
        );
        cache.touch();
        assert_eq!(cache.get_team_id("dup"), None);
        assert_eq!(cache.get_source_id(4, "src"), None);
    }
}
