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
        self.data
            .teams
            .iter()
            .find(|(k, _)| k.eq_ignore_ascii_case(name))
            .map(|(_, t)| t.id)
    }

    pub fn get_source_id(&self, team_id: i64, source_name: &str) -> Option<i64> {
        if self.is_expired() {
            return None;
        }
        self.data
            .teams
            .values()
            .find(|t| t.id == team_id)
            .and_then(|t| {
                t.sources
                    .iter()
                    .find(|(k, _)| k.eq_ignore_ascii_case(source_name))
                    .map(|(_, id)| *id)
            })
    }

    pub fn set_teams(&mut self, teams: &[(String, i64)]) {
        for (name, id) in teams {
            self.data
                .teams
                .entry(name.clone())
                .and_modify(|t| t.id = *id)
                .or_insert_with(|| TeamCache {
                    id: *id,
                    sources: HashMap::new(),
                });
        }
        self.touch();
        self.save_to_disk();
    }

    pub fn set_sources(&mut self, team_id: i64, sources: &[(String, i64)]) {
        if let Some(team) = self.data.teams.values_mut().find(|t| t.id == team_id) {
            for (name, id) in sources {
                team.sources.insert(name.clone(), *id);
            }
            self.touch();
            self.save_to_disk();
            return;
        }

        let key = format!("id:{}", team_id);
        let team = self.data.teams.entry(key).or_insert_with(|| TeamCache {
            id: team_id,
            sources: HashMap::new(),
        });
        for (name, id) in sources {
            team.sources.insert(name.clone(), *id);
        }
        self.touch();
        self.save_to_disk();
    }

    pub fn clear(&mut self) {
        self.data = CacheData::default();
        fs::remove_file(&self.path).ok();
    }
}

pub fn parse_identifier(input: &str) -> Identifier {
    if input.chars().all(|c| c.is_ascii_digit())
        && let Ok(id) = input.parse::<i64>()
    {
        return Identifier::Id(id);
    }
    Identifier::Name(input.to_string())
}

#[derive(Debug, Clone)]
pub enum Identifier {
    Id(i64),
    Name(String),
}
