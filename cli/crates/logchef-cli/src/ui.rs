//! Shared human-output helpers: TTY/`--quiet` gating, number formatting, a
//! small SQL/LogsQL/LogQL syntax highlighter, an elapsed spinner, and the top-level
//! error reporter with actionable hints.
//!
//! Everything here is for human `text` output only. Machine output
//! (`--output json`/`jsonl`) and pipes must stay clean and stable, so callers
//! gate every affordance below through [`human`] / [`stderr_human`] (which are
//! false when stdout/stderr is not a TTY, or when `--quiet` is set).

use std::io::{IsTerminal, Write};
use std::sync::atomic::{AtomicBool, Ordering};

use serde::Serialize;

use crate::cli::OutputVersion;

/// Deterministic process exit codes under output version 2 (RFC 0012).
pub const EXIT_UNEXPECTED: i32 = 1;
pub const EXIT_AUTH: i32 = 3;
pub const EXIT_FORBIDDEN: i32 = 4;
pub const EXIT_NOT_FOUND: i32 = 5;
pub const EXIT_CONFLICT: i32 = 6;
pub const EXIT_INVALID_INPUT: i32 = 7;
pub const EXIT_TRANSIENT: i32 = 8;

/// Tracks whether raw streamed stdout bytes ended mid-line so a subsequent v2
/// JSON error starts on its own parseable line.
static STDOUT_NEEDS_NEWLINE: AtomicBool = AtomicBool::new(false);

/// Records whether the last raw chunk written to stdout ended with `\n`.
pub fn note_stdout_bytes(bytes: &[u8]) {
    if let Some(&last) = bytes.last() {
        STDOUT_NEEDS_NEWLINE.store(last != b'\n', Ordering::Relaxed);
    }
}

/// Uniform paged list envelope for `--output-version 2 --output json`.
/// `next_cursor` is serialized as `null` on the last page.
#[derive(Debug, Serialize)]
pub struct PagedList<'a, T: Serialize> {
    pub items: &'a [T],
    pub next_cursor: Option<&'a str>,
}

impl<'a, T: Serialize> PagedList<'a, T> {
    pub fn new(items: &'a [T], next_cursor: Option<&'a str>) -> Self {
        Self {
            items,
            next_cursor: next_cursor.filter(|c| !c.is_empty()),
        }
    }
}

/// Canonical write action values for the output version 2 write envelope.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum WriteAction {
    Created,
    Updated,
    Unchanged,
    Deleted,
    Sent,
}

/// Uniform write envelope for `--output-version 2 --output json`.
#[derive(Debug, Serialize)]
pub struct WriteEnvelope {
    pub action: WriteAction,
    pub dry_run: bool,
    pub data: serde_json::Value,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub changes: Option<serde_json::Value>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub preview: Option<serde_json::Value>,
}

impl WriteEnvelope {
    pub fn new(action: WriteAction, dry_run: bool, data: serde_json::Value) -> Self {
        Self {
            action,
            dry_run,
            data,
            changes: None,
            preview: None,
        }
    }

    pub fn with_changes(mut self, changes: Option<serde_json::Value>) -> Self {
        self.changes = changes;
        self
    }

    pub fn with_preview(mut self, preview: Option<serde_json::Value>) -> Self {
        self.preview = preview;
        self
    }
}

/// Prints a write command's JSON output using either the legacy v1 payload or
/// the uniform v2 [`WriteEnvelope`].
pub fn print_write(
    version: OutputVersion,
    v1_json: serde_json::Value,
    envelope: WriteEnvelope,
) -> anyhow::Result<()> {
    let rendered = match version {
        OutputVersion::V1 => serde_json::to_string_pretty(&v1_json)?,
        OutputVersion::V2 => serde_json::to_string_pretty(&envelope)?,
    };
    println!("{rendered}");
    Ok(())
}

/// Prints an empty-list response: under v2, JSON emits `[]` and JSONL emits
/// nothing; under v1 and human formats, prints `empty_message`.
pub fn print_empty_list(
    version: OutputVersion,
    is_json: bool,
    is_jsonl: bool,
    empty_message: &str,
) {
    match (version, is_json, is_jsonl) {
        (OutputVersion::V2, true, _) => println!("[]"),
        (OutputVersion::V2, _, true) => {}
        _ => println!("{empty_message}"),
    }
}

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
    if n.unsigned_abs() < 1000 {
        return n.to_string();
    }
    let mut num = n.unsigned_abs() as f64 / 1e3;
    let mut suffix = "k";
    // Rounds first, so 999_999 is 1.0M and not 1000k.
    for larger in ["M", "B", "T"] {
        if num.round() < 1000.0 {
            break;
        }
        num /= 1e3;
        suffix = larger;
    }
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
    /// Keep output version 1's legacy `invalid_input` stderr JSON shape while
    /// preserving the HTTP status and `error_type` for output version 2.
    pub v1_local_json: bool,
}

impl PlainApiError {
    pub fn new(
        status: Option<u16>,
        message: impl Into<String>,
        error_type: Option<String>,
    ) -> Self {
        Self {
            status,
            message: message.into(),
            error_type,
            v1_local_json: false,
        }
    }

    pub fn preserve_v1_as_local(mut self) -> Self {
        self.v1_local_json = true;
        self
    }
}

impl std::fmt::Display for PlainApiError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.message)
    }
}

impl std::error::Error for PlainApiError {}

/// Renders a failed command according to the selected output contract version:
///
/// - Output version 1 (default): identical to legacy behavior. With
///   `--output json|jsonl`, writes one JSON error object on stderr (and the
///   legacy `auth_required` JSON object on stdout for auth failures). In text
///   mode, renders `Error:` + optional interactive `→` hint on stderr.
/// - Output version 2: with any machine-readable `--output` format
///   (`json|jsonl|json-flat|csv|msg`), writes one structured
///   `{"error": {status, error_type, message, hint, retryable, ...}}` JSON
///   object to stdout (preceded by a newline if partial streamed output did
///   not end in one) and a human summary (`Error: ...`, plus interactive `→`
///   hint unless `--quiet`) to stderr. In text mode, keeps stdout empty and
///   renders `Error:` + optional interactive `→` hint on stderr.
pub fn report_error(
    err: &anyhow::Error,
    quiet: bool,
    json_output: bool,
    output_version: OutputVersion,
) {
    if json_output {
        match output_version {
            OutputVersion::V1 => {
                if let Some(object) = auth_json_error(err) {
                    let _ = writeln!(std::io::stdout(), "{object}");
                }
                eprintln!("{}", stderr_json_error(err));
            }
            OutputVersion::V2 => {
                let info = classify_v2_error(err);
                // A closed stdout (`| head`) must not turn the error into a panic.
                let mut stdout = std::io::stdout();
                if STDOUT_NEEDS_NEWLINE.swap(false, Ordering::Relaxed) {
                    let _ = writeln!(stdout);
                }
                let _ = writeln!(stdout, "{}", info.to_json());
                eprintln!("Error: {}", info.message);
                if stderr_human(quiet)
                    && let Some(hint) = &info.hint
                {
                    eprintln!("\n  → {hint}");
                }
            }
        }
        return;
    }
    eprintln!("Error: {err:?}");
    if stderr_human(quiet)
        && let Some(hint) = hint_for_error(err)
    {
        eprintln!("\n  → {hint}");
    }
}

/// Process exit code for a failed command. Output version 1 always exits 1
/// (plus clap's 2 on argument parsing errors); output version 2 maps failures
/// deterministically to codes 1 and 3–8.
pub fn exit_code(err: &anyhow::Error, output_version: OutputVersion) -> i32 {
    match output_version {
        OutputVersion::V1 => EXIT_UNEXPECTED,
        OutputVersion::V2 => classify_v2_error(err).exit_code,
    }
}

/// The structured JSON error object written to stdout under output version 2.
#[cfg(test)]
pub fn v2_json_error(err: &anyhow::Error) -> serde_json::Value {
    classify_v2_error(err).to_json()
}

struct V2ErrorInfo {
    exit_code: i32,
    status: Option<u16>,
    error_type: String,
    message: String,
    hint: Option<String>,
    retryable: bool,
    approval_id: Option<String>,
    approval_url: Option<String>,
    candidates: Option<Vec<logchef_core::error::IdentifierCandidate>>,
}

impl V2ErrorInfo {
    fn local(
        exit_code: i32,
        error_type: &str,
        message: String,
        hint: Option<String>,
        retryable: bool,
    ) -> Self {
        Self {
            exit_code,
            status: None,
            error_type: error_type.to_owned(),
            message,
            hint,
            retryable,
            approval_id: None,
            approval_url: None,
            candidates: None,
        }
    }

    fn to_json(&self) -> serde_json::Value {
        let mut inner = serde_json::Map::new();
        inner.insert("status".into(), serde_json::json!(self.status));
        inner.insert("error_type".into(), serde_json::json!(self.error_type));
        inner.insert("message".into(), serde_json::json!(self.message));
        inner.insert("hint".into(), serde_json::json!(self.hint));
        inner.insert("retryable".into(), serde_json::json!(self.retryable));
        if let Some(approval_id) = &self.approval_id {
            inner.insert("approval_id".into(), serde_json::json!(approval_id));
        }
        if let Some(approval_url) = &self.approval_url {
            inner.insert("approval_url".into(), serde_json::json!(approval_url));
        }
        if let Some(candidates) = &self.candidates {
            inner.insert("candidates".into(), serde_json::json!(candidates));
        }
        serde_json::json!({ "error": serde_json::Value::Object(inner) })
    }
}

fn classify_v2_error(err: &anyhow::Error) -> V2ErrorInfo {
    use logchef_core::Error;

    for cause in err.chain() {
        if let Some(plain) = cause.downcast_ref::<PlainApiError>() {
            let (exit_code, retryable) =
                classify_http_error(plain.status, plain.error_type.as_deref());
            return V2ErrorInfo {
                exit_code,
                status: plain.status,
                error_type: plain
                    .error_type
                    .clone()
                    .unwrap_or_else(|| "api_error".to_owned()),
                message: plain.message.clone(),
                hint: None,
                retryable,
                approval_id: None,
                approval_url: None,
                candidates: None,
            };
        }
        if let Some(core) = cause.downcast_ref::<Error>() {
            return match core {
                Error::AuthRequired { reason, fix } => V2ErrorInfo::local(
                    EXIT_AUTH,
                    "auth_required",
                    reason.clone(),
                    Some(fix.clone()),
                    false,
                ),
                Error::Api {
                    status,
                    message,
                    error_type,
                    approval_id,
                    approval_url,
                } => {
                    let (exit_code, retryable) =
                        classify_http_error(*status, error_type.as_deref());
                    V2ErrorInfo {
                        exit_code,
                        status: *status,
                        error_type: error_type.clone().unwrap_or_else(|| "api_error".to_owned()),
                        message: message.clone(),
                        hint: hint_for_error(err),
                        retryable,
                        approval_id: approval_id.clone(),
                        approval_url: approval_url.clone(),
                        candidates: None,
                    }
                }
                Error::NotFound { message } => V2ErrorInfo::local(
                    EXIT_NOT_FOUND,
                    "not_found",
                    message.clone(),
                    hint_for_error(err),
                    false,
                ),
                Error::AmbiguousIdentifier {
                    candidates,
                    message,
                } => V2ErrorInfo {
                    candidates: Some(candidates.clone()),
                    ..V2ErrorInfo::local(
                        EXIT_CONFLICT,
                        "ambiguous_identifier",
                        message.clone(),
                        hint_for_error(err),
                        false,
                    )
                },
                Error::InvalidInput(message) => V2ErrorInfo::local(
                    EXIT_INVALID_INPUT,
                    "invalid_input",
                    message.clone(),
                    hint_for_error(err),
                    false,
                ),
                Error::Network(_) => V2ErrorInfo::local(
                    EXIT_TRANSIENT,
                    "network_error",
                    format!("{err:#}"),
                    hint_for_error(err),
                    true,
                ),
                Error::OAuth(_)
                | Error::OAuthRedirect { .. }
                | Error::AuthCancelled
                | Error::AuthTimeout => {
                    let (error_type, retryable) = match core {
                        Error::AuthTimeout => ("auth_timeout", true),
                        Error::AuthCancelled => ("auth_cancelled", false),
                        _ => ("oauth_error", false),
                    };
                    V2ErrorInfo::local(
                        EXIT_AUTH,
                        error_type,
                        format!("{err:#}"),
                        hint_for_error(err),
                        retryable,
                    )
                }
                Error::Config(_) => V2ErrorInfo::local(
                    EXIT_INVALID_INPUT,
                    "config_error",
                    format!("{err:#}"),
                    hint_for_error(err),
                    false,
                ),
                Error::InvalidUrl(_) => V2ErrorInfo::local(
                    EXIT_INVALID_INPUT,
                    "invalid_input",
                    format!("{err:#}"),
                    hint_for_error(err),
                    false,
                ),
                Error::Other(_) | Error::Io(_) | Error::Json(_) => V2ErrorInfo::local(
                    EXIT_UNEXPECTED,
                    "unexpected_error",
                    format!("{err:#}"),
                    hint_for_error(err),
                    false,
                ),
            };
        }
        if cause.downcast_ref::<reqwest::Error>().is_some() {
            return V2ErrorInfo::local(
                EXIT_TRANSIENT,
                "network_error",
                format!("{err:#}"),
                hint_for_error(err),
                true,
            );
        }
        if cause.downcast_ref::<std::io::Error>().is_some()
            || cause.downcast_ref::<serde_json::Error>().is_some()
        {
            return V2ErrorInfo::local(
                EXIT_UNEXPECTED,
                "unexpected_error",
                format!("{err:#}"),
                hint_for_error(err),
                false,
            );
        }
        if cause.downcast_ref::<url::ParseError>().is_some()
            || cause.downcast_ref::<std::num::ParseIntError>().is_some()
            || cause.downcast_ref::<chrono::ParseError>().is_some()
        {
            return V2ErrorInfo::local(
                EXIT_INVALID_INPUT,
                "invalid_input",
                format!("{err:#}"),
                hint_for_error(err),
                false,
            );
        }
    }

    let message = format!("{err:#}");
    let lower = message.to_ascii_lowercase();
    if lower.contains("not authenticated")
        || lower.contains("no context configured")
        || lower.contains("run 'logchef auth'")
        || lower.contains("token required")
    {
        return V2ErrorInfo::local(
            EXIT_AUTH,
            "auth_required",
            message,
            hint_for_error(err),
            false,
        );
    }

    V2ErrorInfo::local(
        EXIT_UNEXPECTED,
        "unexpected_error",
        message,
        hint_for_error(err),
        false,
    )
}

fn classify_http_error(status: Option<u16>, error_type: Option<&str>) -> (i32, bool) {
    use logchef_core::error::{
        APPROVAL_REQUIRED, IDEMPOTENCY_CONFLICT, IDEMPOTENCY_IN_PROGRESS, INSUFFICIENT_SCOPE,
        MANAGED_RESOURCE, OUTBOUND_APPROVAL_REQUIRED, SESSION_REQUIRED, TOO_MANY_PENDING_APPROVALS,
        WRITE_GRANT_EXPIRED,
    };

    match error_type {
        Some(SESSION_REQUIRED) => return (EXIT_AUTH, false),
        Some(APPROVAL_REQUIRED) => return (EXIT_FORBIDDEN, true),
        Some(
            INSUFFICIENT_SCOPE
            | WRITE_GRANT_EXPIRED
            | OUTBOUND_APPROVAL_REQUIRED
            | MANAGED_RESOURCE
            | "DEMO_INSTANCE",
        ) => {
            return (EXIT_FORBIDDEN, false);
        }
        Some(TOO_MANY_PENDING_APPROVALS) => return (EXIT_TRANSIENT, true),
        Some(IDEMPOTENCY_IN_PROGRESS) => return (EXIT_CONFLICT, true),
        Some(IDEMPOTENCY_CONFLICT | "revision_mismatch") => return (EXIT_CONFLICT, false),
        _ => {}
    }

    match status {
        Some(401) => (EXIT_AUTH, false),
        Some(403) => (EXIT_FORBIDDEN, false),
        Some(404) => (EXIT_NOT_FOUND, false),
        Some(408 | 429 | 500..=599) => (EXIT_TRANSIENT, true),
        Some(409 | 412 | 428) => (EXIT_CONFLICT, false),
        Some(400 | 413 | 415 | 422) => (EXIT_INVALID_INPUT, false),
        _ => match error_type {
            Some("AuthenticationError") => (EXIT_AUTH, false),
            Some("AuthorizationError") => (EXIT_FORBIDDEN, false),
            Some("NotFoundError") => (EXIT_NOT_FOUND, false),
            Some("ConflictError") => (EXIT_CONFLICT, false),
            Some("ValidationError" | "ActivityUnsupported" | "ActivityLimitExceeded") => {
                (EXIT_INVALID_INPUT, false)
            }
            Some("DatabaseError" | "ExternalServiceError") => (EXIT_TRANSIENT, true),
            _ => (EXIT_UNEXPECTED, false),
        },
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
            if !plain.v1_local_json {
                return api_json_error(&plain.message, plain.status, plain.error_type.as_deref());
            }
            continue;
        }
        if let Some(logchef_core::Error::Api {
            status,
            message,
            error_type,
            ..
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

/// True when the invoked command (or subcommand) requested machine-readable
/// `--output` that should receive JSON errors. Under v1, only `json` and
/// `jsonl` match (preserving legacy behavior); under v2, every machine-readable
/// format (`json`, `jsonl`, `json-flat`, `csv`, `msg`) emits the structured
/// JSON error on stdout.
pub fn wants_json_output(matches: &clap::ArgMatches, output_version: OutputVersion) -> bool {
    let mut level = Some(matches);
    while let Some(m) = level {
        if let Ok(Some(mut values)) = m.try_get_raw("output")
            && values.any(|v| match output_version {
                OutputVersion::V1 => v == "json" || v == "jsonl",
                OutputVersion::V2 => {
                    v == "json" || v == "jsonl" || v == "json-flat" || v == "csv" || v == "msg"
                }
            })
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
        if cause.downcast_ref::<reqwest::Error>().is_some() {
            return Some(
                "can't reach the server — check the URL/connection, then `logchef doctor`".into(),
            );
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
    use logchef_core::error::{
        OUTBOUND_APPROVAL_REQUIRED, SESSION_REQUIRED, TOO_MANY_PENDING_APPROVALS,
    };
    match err {
        // The message already names the fix.
        Error::AuthRequired { .. } => None,
        Error::Api {
            error_type: Some(kind),
            ..
        } if kind == OUTBOUND_APPROVAL_REQUIRED => Some(
            "this alert sends to an outside destination and requires a browser session in the web UI or an API token"
                .into(),
        ),
        Error::Api {
            error_type: Some(kind),
            ..
        } if kind == SESSION_REQUIRED => Some(
            "this action requires a browser session in the web UI; bearer tokens cannot perform it"
                .into(),
        ),
        Error::Api {
            error_type: Some(kind),
            ..
        } if kind == TOO_MANY_PENDING_APPROVALS => {
            Some("review pending approvals in Connected Apps (/settings/connected-apps)".into())
        }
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
        Error::AmbiguousIdentifier { .. } => Some("pass the numeric ID instead".into()),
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
        let err = anyhow::Error::new(PlainApiError::new(
            Some(403),
            "Only the creator of alert rule 4 or a global admin can edit it.",
            Some("AuthorizationError".into()),
        ));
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
    fn v1_always_exits_1_while_v2_maps_exit_codes_deterministically() {
        use logchef_core::Error;
        use logchef_core::error::IdentifierCandidate;

        let cases: Vec<(anyhow::Error, i32, bool)> = vec![
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(401),
                    "Invalid token",
                    Some("AuthenticationError".into()),
                )),
                EXIT_AUTH,
                false,
            ),
            (
                anyhow::Error::new(Error::auth_required("prod", "Grant revoked")),
                EXIT_AUTH,
                false,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(401),
                    "Use the web UI",
                    Some("session_required".into()),
                )),
                EXIT_AUTH,
                false,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(403),
                    "Service accounts are session-only",
                    Some("session_required".into()),
                )),
                EXIT_AUTH,
                false,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(403),
                    "Forbidden",
                    Some("AuthorizationError".into()),
                )),
                EXIT_FORBIDDEN,
                false,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(403),
                    "Outbound destination requires browser session or API token",
                    Some("outbound_approval_required".into()),
                )),
                EXIT_FORBIDDEN,
                false,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(403),
                    "Managed by config",
                    Some("ManagedResourceError".into()),
                )),
                EXIT_FORBIDDEN,
                false,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(404),
                    "Alert not found",
                    Some("NotFoundError".into()),
                )),
                EXIT_NOT_FOUND,
                false,
            ),
            (
                anyhow::Error::new(Error::not_found("Alert 'missing' not found")),
                EXIT_NOT_FOUND,
                false,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(409),
                    "Revision conflict",
                    Some("ConflictError".into()),
                )),
                EXIT_CONFLICT,
                false,
            ),
            (
                anyhow::Error::new(Error::ambiguous_identifier(
                    vec![
                        IdentifierCandidate {
                            id: 1,
                            name: "404".into(),
                        },
                        IdentifierCandidate {
                            id: 2,
                            name: "404".into(),
                        },
                    ],
                    "Saved query name '404' is ambiguous",
                )),
                EXIT_CONFLICT,
                false,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(400),
                    "Invalid query",
                    Some("ValidationError".into()),
                )),
                EXIT_INVALID_INPUT,
                false,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(422),
                    "Unprocessable",
                    Some("ValidationError".into()),
                )),
                EXIT_INVALID_INPUT,
                false,
            ),
            (
                anyhow::Error::new(Error::invalid_input("Invalid numeric ID 'abc'")),
                EXIT_INVALID_INPUT,
                false,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(408),
                    "Request timeout",
                    Some("GeneralError".into()),
                )),
                EXIT_TRANSIENT,
                true,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(429),
                    "Too many requests",
                    Some("GeneralError".into()),
                )),
                EXIT_TRANSIENT,
                true,
            ),
            (
                anyhow::Error::new(Error::api_with_type(
                    Some(503),
                    "Service unavailable",
                    Some("GeneralError".into()),
                )),
                EXIT_TRANSIENT,
                true,
            ),
            (
                anyhow::Error::new(Error::other("Failed to parse response: EOF")),
                EXIT_UNEXPECTED,
                false,
            ),
            (
                anyhow::Error::new(std::io::Error::other("disk full")),
                EXIT_UNEXPECTED,
                false,
            ),
            (
                anyhow::anyhow!("unclassified failure"),
                EXIT_UNEXPECTED,
                false,
            ),
        ];

        for (err, want_code, want_retryable) in cases {
            assert_eq!(exit_code(&err, OutputVersion::V1), EXIT_UNEXPECTED, "{err}");
            assert_eq!(exit_code(&err, OutputVersion::V2), want_code, "{err}");
            let json = v2_json_error(&err);
            assert_eq!(json["error"]["retryable"], want_retryable, "{json}");
        }
    }

    #[test]
    fn v2_classifies_serde_json_decode_errors_as_unexpected_while_v1_stays_unchanged() {
        let decode_err = serde_json::from_str::<serde_json::Value>("{broken").unwrap_err();
        let core_json_err = anyhow::Error::new(logchef_core::Error::Json(decode_err));
        assert_eq!(
            exit_code(&core_json_err, OutputVersion::V2),
            EXIT_UNEXPECTED
        );
        let v2_core = v2_json_error(&core_json_err);
        assert_eq!(v2_core["error"]["error_type"], "unexpected_error");
        assert_eq!(v2_core["error"]["retryable"], false);
        assert_eq!(
            exit_code(&core_json_err, OutputVersion::V1),
            EXIT_UNEXPECTED
        );
        assert_eq!(
            stderr_json_error(&core_json_err)["error"]["error_type"],
            "invalid_input"
        );

        let wrapped_decode_err =
            anyhow::Error::new(serde_json::from_str::<serde_json::Value>("{broken").unwrap_err())
                .context("Failed to read the schema advisor response");
        assert_eq!(
            exit_code(&wrapped_decode_err, OutputVersion::V2),
            EXIT_UNEXPECTED
        );
        let v2_wrapped = v2_json_error(&wrapped_decode_err);
        assert_eq!(v2_wrapped["error"]["error_type"], "unexpected_error");
        assert_eq!(v2_wrapped["error"]["retryable"], false);
        assert_eq!(
            exit_code(&wrapped_decode_err, OutputVersion::V1),
            EXIT_UNEXPECTED
        );
        assert_eq!(
            stderr_json_error(&wrapped_decode_err)["error"]["error_type"],
            "invalid_input"
        );
    }

    #[test]
    fn v2_json_error_emits_outbound_hint_and_candidates_fields() {
        let outbound_err = anyhow::Error::new(logchef_core::Error::api_with_type(
            Some(403),
            "Attaching an outside notification destination is not allowed for OAuth sign-ins.",
            Some("outbound_approval_required".into()),
        ));
        let json = v2_json_error(&outbound_err);
        assert_eq!(json["error"]["status"], 403);
        assert_eq!(json["error"]["error_type"], "outbound_approval_required");
        assert_eq!(json["error"]["retryable"], false);
        let hint = json["error"]["hint"].as_str().unwrap();
        assert!(hint.contains("outside"), "{json}");
        assert!(
            hint.contains("browser session") && hint.contains("API token"),
            "{json}"
        );
        assert!(!hint.contains("--approval"), "{json}");

        let ambiguous = anyhow::Error::new(logchef_core::Error::ambiguous_identifier(
            vec![
                logchef_core::error::IdentifierCandidate {
                    id: 10,
                    name: "errors".into(),
                },
                logchef_core::error::IdentifierCandidate {
                    id: 11,
                    name: "errors".into(),
                },
            ],
            "Saved query name 'errors' is ambiguous",
        ));
        let json = v2_json_error(&ambiguous);
        assert_eq!(json["error"]["status"], serde_json::Value::Null);
        assert_eq!(json["error"]["error_type"], "ambiguous_identifier");
        assert_eq!(json["error"]["hint"], "pass the numeric ID instead");
        assert_eq!(
            json["error"]["candidates"],
            serde_json::json!([
                {"id": 10, "name": "errors"},
                {"id": 11, "name": "errors"}
            ])
        );
    }

    #[test]
    fn v2_envelopes_serialize_with_contract_shapes() {
        let page = PagedList::new(&[1, 2], Some("cur-1"));
        assert_eq!(
            serde_json::to_value(page).unwrap(),
            serde_json::json!({"items": [1, 2], "next_cursor": "cur-1"})
        );
        let last_page = PagedList::new(&[3], None);
        assert_eq!(
            serde_json::to_value(last_page).unwrap(),
            serde_json::json!({"items": [3], "next_cursor": null})
        );

        let write = WriteEnvelope::new(WriteAction::Updated, true, serde_json::json!({"id": 42}))
            .with_changes(Some(serde_json::json!({
                "threshold_value": {"from": 10, "to": 25}
            })))
            .with_preview(Some(
                serde_json::json!({"value": 12, "threshold_met": true}),
            ));
        assert_eq!(
            serde_json::to_value(write).unwrap(),
            serde_json::json!({
                "action": "updated",
                "dry_run": true,
                "data": {"id": 42},
                "changes": {"threshold_value": {"from": 10, "to": 25}},
                "preview": {"value": 12, "threshold_met": true}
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
        assert_eq!(compact(999_499), "999k");
        assert_eq!(compact(999_999), "1.0M");
        assert_eq!(compact(-999_999), "-1.0M");
        assert_eq!(compact(999_999_999), "1.0B");
        assert_eq!(compact(999_999_999_999), "1.0T");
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
