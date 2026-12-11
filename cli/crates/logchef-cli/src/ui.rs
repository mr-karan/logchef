//! Shared human-output helpers: TTY/`--quiet` gating, number formatting, a
//! small SQL/LogsQL/LogQL syntax highlighter, an elapsed spinner, and the top-level
//! error reporter with actionable hints.
//!
//! Everything here is for human `text` output only. Machine output
//! (`--output json`/`jsonl`) and pipes must stay clean and stable, so callers
//! gate every affordance below through [`human`] / [`stderr_human`] (which are
//! false when stdout/stderr is not a TTY, or when `--quiet` is set).

use std::io::{IsTerminal, Write};

/// True when human "chrome" tied to stdout (stats lines, colored/highlighted
/// stdout, tables) should be shown: stdout is a TTY and `--quiet` is unset.
/// Piping stdout or passing `--quiet` makes this false, keeping json/jsonl and
/// redirected output byte-for-byte clean.
pub fn human(quiet: bool) -> bool {
    !quiet && std::io::stdout().is_terminal()
}

/// True when a stderr-only affordance (spinner, `--show-sql` trace, error
/// hint) is appropriate: stderr is a TTY and `--quiet` is unset. Independent
/// of stdout, so these never contaminate piped stdout.
pub fn stderr_human(quiet: bool) -> bool {
    !quiet && std::io::stderr().is_terminal()
}

/// True when the CLI may prompt or open a browser: stdin is a terminal and
/// `CI` is unset. Scripts, pipes, and CI never block on input.
pub fn interactive() -> bool {
    std::io::stdin().is_terminal() && !crate::env_flags::ci()
}

/// Cuts `value` to `width` characters, ending a cut value with `…`.
pub fn truncate(value: &str, width: usize) -> String {
    if value.chars().count() <= width {
        return value.to_owned();
    }
    let mut out: String = value.chars().take(width.saturating_sub(1)).collect();
    out.push('…');
    out
}

/// Formats an integer with thousands separators: `1234567` → `"1,234,567"`.
pub fn thousands(n: i64) -> String {
    let digits = n.unsigned_abs().to_string();
    let len = digits.len();
    let mut out = String::with_capacity(len + len / 3 + 1);
    if n < 0 {
        out.push('-');
    }
    for (i, ch) in digits.chars().enumerate() {
        if i != 0 && (len - i).is_multiple_of(3) {
            out.push(',');
        }
        out.push(ch);
    }
    out
}

/// Compact human count: `1234` → `"1.2k"`, `3_400_000` → `"3.4M"`. Values
/// under 1000 are returned as plain integers.
pub fn compact(n: i64) -> String {
    let sign = if n < 0 { "-" } else { "" };
    let v = n.unsigned_abs() as f64;
    let (num, suffix) = if v >= 1e12 {
        (v / 1e12, "T")
    } else if v >= 1e9 {
        (v / 1e9, "B")
    } else if v >= 1e6 {
        (v / 1e6, "M")
    } else if v >= 1e3 {
        (v / 1e3, "k")
    } else {
        return format!("{}{}", sign, n.unsigned_abs());
    };
    if num >= 100.0 {
        format!("{}{:.0}{}", sign, num, suffix)
    } else {
        format!("{}{:.1}{}", sign, num, suffix)
    }
}

/// Prints the standard `N logs | Xms | R rows read` summary to stderr with
/// counts humanized. No-op unless [`human`] (so it never appears in piped
/// output or under `--quiet`).
pub fn print_stats(quiet: bool, count: usize, exec_ms: i64, rows_read: i64) {
    if !human(quiet) {
        return;
    }
    eprintln!(
        "\n{} logs | {}ms | {} rows read",
        thousands(count as i64),
        thousands(exec_ms),
        thousands(rows_read)
    );
}

// ANSI styles for the tiny query highlighter. Kept local so machine output
// never touches them.
const RESET: &str = "\x1b[0m";
const KW: &str = "\x1b[1;36m"; // bold cyan — keywords
const STR: &str = "\x1b[32m"; // green — string literals
const NUM: &str = "\x1b[33m"; // yellow — numbers
const DIM: &str = "\x1b[2m"; // dim — pipes/operators

const SQL_KEYWORDS: &[&str] = &[
    "SELECT", "FROM", "WHERE", "AND", "OR", "NOT", "GROUP", "BY", "ORDER", "LIMIT", "HAVING", "AS",
    "BETWEEN", "IN", "LIKE", "ILIKE", "ASC", "DESC", "ON", "JOIN", "LEFT", "RIGHT", "INNER",
    "OUTER", "SETTINGS", "FORMAT", "WITH", "DISTINCT", "NULL", "IS", "CASE", "WHEN", "THEN",
    "ELSE", "END", "INTERVAL", "UNION", "ALL", "USING", "PREWHERE", "ARRAY",
];

const LOGSQL_KEYWORDS: &[&str] = &[
    "stats",
    "count",
    "count_uniq",
    "uniq",
    "sum",
    "avg",
    "min",
    "max",
    "sort",
    "by",
    "limit",
    "fields",
    "filter",
    "head",
    "offset",
    "keep",
    "delete",
    "rename",
    "and",
    "or",
    "not",
];

const LOGQL_KEYWORDS: &[&str] = &[
    "by",
    "without",
    "and",
    "or",
    "unless",
    "on",
    "ignoring",
    "group_left",
    "group_right",
    "bool",
    "offset",
    "json",
    "logfmt",
    "regexp",
    "pattern",
    "unpack",
    "line_format",
    "label_format",
    "keep",
    "drop",
    "decolorize",
    "unwrap",
    "rate",
    "count_over_time",
    "bytes_over_time",
    "bytes_rate",
    "sum_over_time",
    "avg_over_time",
    "min_over_time",
    "max_over_time",
    "quantile_over_time",
    "first_over_time",
    "last_over_time",
    "absent_over_time",
    "sum",
    "avg",
    "min",
    "max",
    "count",
    "stddev",
    "stdvar",
    "topk",
    "bottomk",
    "sort",
    "sort_desc",
];

/// Syntax-highlights a generated backend query for human display. `language`
/// is the server's `generated_query_language` (`"clickhouse-sql"`, `"logsql"`,
/// `"logql"`, or `None`). Returns the input unchanged when `enabled` is false so piped /
/// `--quiet` output stays plain.
pub fn highlight_query(query: &str, language: Option<&str>, enabled: bool) -> String {
    if !enabled {
        return query.to_string();
    }
    match language {
        Some("logsql") => highlight_tokens(query, LOGSQL_KEYWORDS),
        Some("logql") => highlight_tokens(query, LOGQL_KEYWORDS),
        _ => highlight_tokens(query, SQL_KEYWORDS),
    }
}

/// Character-scanning highlighter shared by SQL and LogsQL: colors single- and
/// double-quoted string literals, numbers, `|` pipe operators, and any word
/// matching `keywords` (case-insensitive). Everything else is passed through
/// unchanged, so it degrades gracefully on unfamiliar syntax.
fn highlight_tokens(s: &str, keywords: &[&str]) -> String {
    let chars: Vec<char> = s.chars().collect();
    let mut out = String::with_capacity(s.len() + 16);
    let mut i = 0;
    while i < chars.len() {
        let c = chars[i];
        if c == '\'' || c == '"' {
            let quote = c;
            let start = i;
            i += 1;
            while i < chars.len() {
                if chars[i] == '\\' && i + 1 < chars.len() {
                    i += 2;
                    continue;
                }
                if chars[i] == quote {
                    i += 1;
                    break;
                }
                i += 1;
            }
            out.push_str(STR);
            out.extend(chars[start..i].iter());
            out.push_str(RESET);
            continue;
        }
        if c.is_ascii_alphabetic() || c == '_' {
            let start = i;
            while i < chars.len() && (chars[i].is_ascii_alphanumeric() || chars[i] == '_') {
                i += 1;
            }
            let word: String = chars[start..i].iter().collect();
            if keywords.iter().any(|k| k.eq_ignore_ascii_case(&word)) {
                out.push_str(KW);
                out.push_str(&word);
                out.push_str(RESET);
            } else {
                out.push_str(&word);
            }
            continue;
        }
        if c.is_ascii_digit() {
            let start = i;
            while i < chars.len() && (chars[i].is_ascii_digit() || chars[i] == '.') {
                i += 1;
            }
            out.push_str(NUM);
            out.extend(chars[start..i].iter());
            out.push_str(RESET);
            continue;
        }
        if c == '|' {
            out.push_str(DIM);
            out.push('|');
            out.push_str(RESET);
            i += 1;
            continue;
        }
        out.push(c);
        i += 1;
    }
    out
}

/// A minimal stderr spinner for long-running queries. It runs a background
/// task that repaints a braille frame + elapsed seconds on stderr, and clears
/// the line on [`finish`](Spinner::finish). It is inert (prints nothing)
/// unless [`stderr_human`], so it never corrupts piped stdout or `--quiet`
/// runs. Always call `finish()` before printing results.
pub struct Spinner {
    handle: Option<tokio::task::JoinHandle<()>>,
}

impl Spinner {
    pub fn start(quiet: bool, message: &'static str) -> Self {
        if !stderr_human(quiet) {
            return Self { handle: None };
        }
        let handle = tokio::spawn(async move {
            const FRAMES: [char; 10] = ['⠋', '⠙', '⠹', '⠸', '⠼', '⠴', '⠦', '⠧', '⠇', '⠏'];
            let start = std::time::Instant::now();
            let mut frame = 0usize;
            loop {
                eprint!(
                    "\r{}{} {} ({:.1}s){}\x1b[K",
                    DIM,
                    FRAMES[frame % FRAMES.len()],
                    message,
                    start.elapsed().as_secs_f64(),
                    RESET
                );
                let _ = std::io::stderr().flush();
                frame += 1;
                tokio::time::sleep(std::time::Duration::from_millis(90)).await;
            }
        });
        Self {
            handle: Some(handle),
        }
    }

    /// Stops the spinner and clears its line. Safe to call when inert.
    pub fn finish(mut self) {
        if let Some(handle) = self.handle.take() {
            handle.abort();
            eprint!("\r\x1b[K");
            let _ = std::io::stderr().flush();
        }
    }
}

impl Drop for Spinner {
    fn drop(&mut self) {
        if let Some(handle) = &self.handle {
            handle.abort();
        }
    }
}

/// An API error whose message was rewritten by a command while keeping the
/// server's HTTP status and `error_type` for `--output json`. Suppresses
/// generic terminal hints.
#[derive(Debug)]
pub struct PlainApiError {
    pub status: Option<u16>,
    pub message: String,
    pub error_type: Option<String>,
}

impl std::fmt::Display for PlainApiError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.message)
    }
}

impl std::error::Error for PlainApiError {}

/// Renders a failed command to stderr the way anyhow's default `main` would
/// (`Error:` + cause chain), then appends a single actionable `→` hint when
/// stderr is an interactive terminal (and not `--quiet`). Hints are pure human
/// chrome. With `--output json|jsonl`, every failure is written as one JSON
/// error object on stderr (carrying HTTP `status` and `error_type` when
/// available); auth failures also write to stdout for backwards compatibility.
/// The process still exits non-zero.
pub fn report_error(err: &anyhow::Error, quiet: bool, json_output: bool) {
    if json_output {
        if let Some(object) = auth_json_error(err) {
            println!("{object}");
        }
        eprintln!("{}", stderr_json_error(err));
        return;
    }
    eprintln!("Error: {err:?}");
    if stderr_human(quiet)
        && let Some(hint) = hint_for_error(err)
    {
        eprintln!("\n  → {hint}");
    }
}

/// The JSON error object for an auth failure (written to stdout for callers
/// that read stdout on auth failure), or `None` for other errors.
fn auth_json_error(err: &anyhow::Error) -> Option<serde_json::Value> {
    err.chain().find_map(|cause| match cause.downcast_ref() {
        Some(logchef_core::Error::AuthRequired { reason, fix }) => Some(serde_json::json!({
            "error": {
                "type": "auth_required",
                "message": reason,
                "fix": fix,
            }
        })),
        _ => None,
    })
}

/// The structured JSON error object written to stderr when `--output json|jsonl`
/// is set. Preserves HTTP status and `error_type` for API errors and uses
/// `status: null` with a stable `error_type` for local and validation errors.
pub fn stderr_json_error(err: &anyhow::Error) -> serde_json::Value {
    for cause in err.chain() {
        if let Some(logchef_core::Error::AuthRequired { reason, fix }) = cause.downcast_ref() {
            return serde_json::json!({
                "error": {
                    "type": "auth_required",
                    "error_type": "auth_required",
                    "status": null,
                    "message": format!("{reason}. To fix: {fix}"),
                    "fix": fix,
                }
            });
        }
        if let Some(plain) = cause.downcast_ref::<PlainApiError>() {
            return api_json_error(&plain.message, plain.status, plain.error_type.as_deref());
        }
        if let Some(logchef_core::Error::Api {
            status,
            message,
            error_type,
        }) = cause.downcast_ref()
        {
            return api_json_error(message, *status, error_type.as_deref());
        }
        if let Some(logchef_core::Error::Config(_)) = cause.downcast_ref() {
            return local_json_error(&format!("{err:#}"), "config_error");
        }
        if let Some(logchef_core::Error::Network(_)) = cause.downcast_ref() {
            return local_json_error(&format!("{err:#}"), "network_error");
        }
    }
    local_json_error(&format!("{err:#}"), "invalid_input")
}

fn api_json_error(
    message: &str,
    status: Option<u16>,
    error_type: Option<&str>,
) -> serde_json::Value {
    serde_json::json!({
        "error": {
            "message": message,
            "status": status,
            "error_type": error_type.unwrap_or("api_error"),
        }
    })
}

fn local_json_error(message: &str, error_type: &str) -> serde_json::Value {
    serde_json::json!({
        "error": {
            "message": message,
            "status": null,
            "error_type": error_type,
        }
    })
}

/// True when the invoked command (or subcommand) was given `--output json`
/// or `--output jsonl`. Each command defines its own `--output`, so this reads
/// the raw value from whichever level has it.
pub fn wants_json_output(matches: &clap::ArgMatches) -> bool {
    let mut level = Some(matches);
    while let Some(m) = level {
        if let Ok(Some(mut values)) = m.try_get_raw("output")
            && values.any(|v| v == "json" || v == "jsonl")
        {
            return true;
        }
        level = m.subcommand().map(|(_, sub)| sub);
    }
    false
}

/// Maps a failure to a one-line, copy-pasteable next step. Prefers the
/// server's structured `error_type`/status (via the `logchef_core::Error` in
/// the cause chain), then falls back to matching the rendered message text for
/// the locally-generated errors (missing team/source, bad time flags).
pub fn hint_for_error(err: &anyhow::Error) -> Option<String> {
    for cause in err.chain() {
        if cause.downcast_ref::<PlainApiError>().is_some() {
            return None;
        }
        if let Some(core) = cause.downcast_ref::<logchef_core::Error>() {
            if let Some(hint) = hint_for_core(core) {
                return Some(hint);
            }
            if suppress_fallback_hint(core) {
                return None;
            }
        }
    }

    let text = format!("{err:#}").to_lowercase();

    if text.contains("not authenticated")
        || text.contains("no context configured")
        || text.contains("run 'logchef auth'")
        || text.contains("token required")
    {
        return Some(
            "not signed in — run `logchef auth --server <url>`, then `logchef doctor` to verify"
                .into(),
        );
    }
    if text.contains("token") && text.contains("expired") {
        return Some("token expired — run `logchef auth` to sign in again".into());
    }
    if text.contains("does not have access")
        || text.contains("forbidden")
        || text.contains("access to this source")
    {
        return Some("no access to that team/source — check `logchef whoami`".into());
    }
    if text.contains("team") && text.contains("not found") {
        return Some(
            "unknown team — list them with `logchef teams`, then pass -t <id|name>".into(),
        );
    }
    if text.contains("source") && text.contains("not found") {
        return Some(
            "unknown source — list them with `logchef sources -t <team>`, then pass -S <id|name>"
                .into(),
        );
    }
    if text.contains("team not specified") {
        return Some("pass -t <team> or set a default: `logchef config set team <id|name>`".into());
    }
    if text.contains("source not specified") {
        return Some(
            "pass -S <source> or set a default: `logchef config set source <id|name>`".into(),
        );
    }
    if text.contains("invalid duration") {
        return Some("--since takes a relative window like 15m, 1h, 24h, 7d, 2w".into());
    }
    if text.contains("yyyy-mm-dd") || text.contains("invalid time format") {
        return Some(
            "--from/--to must be \"YYYY-MM-DD HH:MM:SS\" in your effective timezone".into(),
        );
    }
    if text.contains("--from requires --to") || text.contains("--to requires --from") {
        return Some("--from and --to must be passed together".into());
    }
    None
}

fn suppress_fallback_hint(err: &logchef_core::Error) -> bool {
    use logchef_core::Error;
    match err {
        Error::AuthRequired { .. } => true,
        err if err.is_oauth_policy_denied() => true,
        Error::Api {
            status: Some(403),
            message,
            ..
        } if is_self_explanatory_403(message) => true,
        _ => false,
    }
}

fn is_self_explanatory_403(message: &str) -> bool {
    let lower = message.to_ascii_lowercase();
    lower.contains("notification destination")
        || lower.contains("use destination")
        || lower.contains("oauth write access is disabled")
        || lower.contains("not allowed for oauth")
        || lower.contains("not available to oauth")
        || lower.contains("requires human approval")
}

fn hint_for_core(err: &logchef_core::Error) -> Option<String> {
    use logchef_core::Error;
    match err {
        // The message already names the fix.
        Error::AuthRequired { .. } => None,
        Error::Api {
            status: Some(401), ..
        } => Some("token invalid or expired — run `logchef auth`".into()),
        // The client or server wrote the fix into the message.
        err if err.is_oauth_policy_denied() => None,
        Error::Api {
            status: Some(403),
            message,
            ..
        } if is_self_explanatory_403(message) => None,
        Error::Api {
            status: Some(403), ..
        } => Some("no access to that team/source — check `logchef whoami`".into()),
        Error::Api {
            error_type: Some(kind),
            ..
        } => hint_for_error_type(kind),
        Error::Network(_) => {
            Some("can't reach the server — check the URL/connection, then `logchef doctor`".into())
        }
        _ => None,
    }
}

fn hint_for_error_type(kind: &str) -> Option<String> {
    match kind {
        "unauthorized" | "authentication_required" | "invalid_token" => {
            Some("run `logchef auth` to sign in again".into())
        }
        "forbidden" => Some("no access to that team/source — check `logchef whoami`".into()),
        "not_found" => {
            Some("that team/source/query doesn't exist — double-check the id/name".into())
        }
        _ => None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_missing_scope_gets_no_access_hint() {
        let err = anyhow::Error::new(logchef_core::Error::api_with_type(
            Some(403),
            "API token does not have the required scope logs:read. A token cannot gain scopes \
             after it is created. Create one with the logs:read scope under your user menu > \
             Profile > API tokens (/settings/profile).",
            Some(logchef_core::error::INSUFFICIENT_SCOPE.into()),
        ));
        assert_eq!(hint_for_error(&err), None);
    }

    #[test]
    fn a_denied_destination_403_gets_no_team_or_source_hint() {
        let err = anyhow::Error::new(logchef_core::Error::api_with_type(
            Some(403),
            "not allowed for this notification destination: you cannot use destination 9",
            Some("AuthorizationError".into()),
        ));
        assert_eq!(hint_for_error(&err), None);
    }

    #[test]
    fn stderr_json_error_preserves_status_and_error_type() {
        let err = anyhow::Error::new(PlainApiError {
            status: Some(403),
            message: "Only the creator of alert rule 4 or a global admin can edit it.".into(),
            error_type: Some("AuthorizationError".into()),
        });
        assert_eq!(hint_for_error(&err), None);
        assert_eq!(
            stderr_json_error(&err),
            serde_json::json!({
                "error": {
                    "message": "Only the creator of alert rule 4 or a global admin can edit it.",
                    "status": 403,
                    "error_type": "AuthorizationError"
                }
            })
        );

        let local = anyhow::anyhow!("The request in 'rule.json' is not valid JSON");
        assert_eq!(
            stderr_json_error(&local),
            serde_json::json!({
                "error": {
                    "message": "The request in 'rule.json' is not valid JSON",
                    "status": null,
                    "error_type": "invalid_input"
                }
            })
        );
    }

    #[test]
    fn thousands_groups_digits() {
        assert_eq!(thousands(0), "0");
        assert_eq!(thousands(42), "42");
        assert_eq!(thousands(1234), "1,234");
        assert_eq!(thousands(1234567), "1,234,567");
        assert_eq!(thousands(-1234567), "-1,234,567");
    }

    #[test]
    fn compact_scales_units() {
        assert_eq!(compact(999), "999");
        assert_eq!(compact(1234), "1.2k");
        assert_eq!(compact(3_400_000), "3.4M");
        assert_eq!(compact(150_000), "150k");
    }

    #[test]
    fn highlight_disabled_is_identity() {
        let sql = "SELECT * FROM logs.app WHERE level = 'error'";
        assert_eq!(highlight_query(sql, Some("clickhouse-sql"), false), sql);
    }

    #[test]
    fn highlight_enabled_wraps_keywords_and_strings() {
        let out = highlight_query("SELECT x WHERE y = 'z'", Some("clickhouse-sql"), true);
        assert!(out.contains(KW));
        assert!(out.contains(STR));
        // The plain text must survive untouched between the escapes.
        assert!(out.contains("SELECT"));
        assert!(out.contains("'z'"));
    }

    #[test]
    fn highlight_logql_uses_logql_keywords() {
        let query = r#"sum by (level) (count_over_time({service_name="api"} |= "error" [5m]))"#;
        let out = highlight_query(query, Some("logql"), true);
        for keyword in ["sum", "by", "count_over_time"] {
            assert!(
                out.contains(&format!("{KW}{keyword}{RESET}")),
                "{keyword} is not highlighted in {out:?}"
            );
        }
        assert!(out.contains(&format!("{STR}\"api\"{RESET}")));
        assert!(out.contains(&format!("{DIM}|{RESET}")));
        // A label name is not a keyword.
        assert!(!out.contains(&format!("{KW}service_name")));
        // SQL keywords mean nothing in LogQL.
        let select = highlight_query(
            "{app=\"x\"} |= \"SELECT\" | json | where",
            Some("logql"),
            true,
        );
        assert!(!select.contains(&format!("{KW}where")));
        assert!(select.contains(&format!("{KW}json{RESET}")));
    }
}
