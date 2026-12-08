package repocheck

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type secretRule struct {
	name    string
	hints   [][]byte
	pattern *regexp.Regexp
}

// High-confidence credential patterns that should never appear in a public
// repository. Patterns are intentionally strict to avoid false positives on
// placeholder test strings. Each rule carries literal hints so the fast path
// skips regex execution under `go test -race`.
var secretRules = []secretRule{
	{
		name:    "GitHub token",
		hints:   [][]byte{[]byte("ghp_"), []byte("gho_"), []byte("ghu_"), []byte("ghs_"), []byte("ghr_"), []byte("github_pat_")},
		pattern: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,})\b`),
	},
	{
		name:    "AWS access key ID",
		hints:   [][]byte{[]byte("AKIA"), []byte("ASIA")},
		pattern: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
	},
	{
		name:    "Slack token",
		hints:   [][]byte{[]byte("xoxb-"), []byte("xoxa-"), []byte("xoxp-"), []byte("xoxr-"), []byte("xoxs-")},
		pattern: regexp.MustCompile(`\bxox[baprs]-\d{10,}-[A-Za-z0-9-]{16,}\b`),
	},
	{
		name:    "Slack incoming webhook URL",
		hints:   [][]byte{[]byte("hooks.slack.com/services/")},
		pattern: regexp.MustCompile(`https://hooks\.slack\.com/services/T[A-Z0-9]{8,}/B[A-Z0-9]{8,}/[A-Za-z0-9]{20,}`),
	},
	{
		name:    "API secret key",
		hints:   [][]byte{[]byte("sk-proj-"), []byte("sk-ant-api03-"), []byte("sk-live_")},
		pattern: regexp.MustCompile(`\bsk-(?:proj-|ant-api03-|live_)[A-Za-z0-9_-]{20,}\b`),
	},
	{
		name:    "PEM private key",
		hints:   [][]byte{[]byte("PRIVATE KEY-----")},
		pattern: regexp.MustCompile(`-{5}BEGIN (?:RSA |EC |OPENSSH |DSA |PGP )?PRIVATE KEY-{5}`),
	},
}

func containsAnyHint(body []byte, hints [][]byte) bool {
	for _, h := range hints {
		if bytes.Contains(body, h) {
			return true
		}
	}
	return false
}

// internalHostURL matches HTTP(S) URLs pointing at private/internal TLD
// suffixes that belong in local or org-specific configs, not a public repo.
var internalHostURL = regexp.MustCompile(`(?i)\bhttps?://[A-Za-z0-9._-]+\.(?:corp|internal|intranet|lan|localdomain)(?:[:/\s"'<>)\]]|$)`)

var skippedHygieneFiles = map[string]bool{
	"go.sum":            true,
	"frontend/bun.lock": true,
	"cli/Cargo.lock":    true,
	"docs/bun.lock":     true,
}

func trackedFiles(t *testing.T) []string {
	t.Helper()
	cmd := exec.Command("git", "ls-files", "-z")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files -z: %v", err)
	}
	var files []string
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		files = append(files, string(entry))
	}
	if len(files) == 0 {
		t.Fatal("git ls-files returned no tracked files")
	}
	return files
}

func isBinarySample(b []byte) bool {
	sample := b
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	return bytes.IndexByte(sample, 0) >= 0
}

// TestNoCommittedLocalStateFiles ensures SQLite databases and local .env files
// are never tracked in git.
func TestNoCommittedLocalStateFiles(t *testing.T) {
	forbiddenExts := []string{".db", ".db-shm", ".db-wal", ".sqlite", ".sqlite3", ".sqlite-shm", ".sqlite-wal"}
	forbiddenBaseNames := []string{".env", ".env.local", ".env.production", ".env.development.local"}

	for _, rel := range trackedFiles(t) {
		lower := strings.ToLower(rel)
		base := strings.ToLower(filepath.Base(rel))
		for _, ext := range forbiddenExts {
			if strings.HasSuffix(lower, ext) {
				t.Errorf("%s: local SQLite state file must not be committed", rel)
			}
		}
		if slices.Contains(forbiddenBaseNames, base) {
			t.Errorf("%s: local environment file must not be committed", rel)
		}
	}
}

// TestNoCommittedSecrets scans tracked text files for high-confidence
// credential patterns.
func TestNoCommittedSecrets(t *testing.T) {
	for _, rel := range trackedFiles(t) {
		if skippedHygieneFiles[rel] {
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatalf("read %s: %v", rel, err)
		}
		if isBinarySample(body) {
			continue
		}
		for _, rule := range secretRules {
			if !containsAnyHint(body, rule.hints) || !rule.pattern.Match(body) {
				continue
			}
			for idx, line := range bytes.Split(body, []byte{'\n'}) {
				if rule.pattern.Match(line) {
					t.Errorf("%s:%d: matched forbidden secret pattern (%s)", rel, idx+1, rule.name)
				}
			}
		}
	}
}

// TestNoInternalHostnames ensures tracked files contain no internal or
// corporate URLs.
func TestNoInternalHostnames(t *testing.T) {
	urlHint := []byte("://")
	for _, rel := range trackedFiles(t) {
		if skippedHygieneFiles[rel] {
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatalf("read %s: %v", rel, err)
		}
		if isBinarySample(body) || !bytes.Contains(body, urlHint) || !internalHostURL.Match(body) {
			continue
		}
		for idx, line := range bytes.Split(body, []byte{'\n'}) {
			if match := internalHostURL.Find(line); match != nil {
				t.Errorf("%s:%d: contains internal URL %q; public repo must not include internal hostnames", rel, idx+1, strings.TrimSpace(string(match)))
			}
		}
	}
}
