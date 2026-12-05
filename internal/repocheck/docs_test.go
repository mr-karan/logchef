// Package repocheck holds the rules about the repository that prose used to
// carry: the agent instructions stay small, a shipped RFC is a short record,
// and every pointer from those documents into the code resolves.
package repocheck

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const root = "../.."

// agentsBudget bounds AGENTS.md, which every agent session loads in full.
const agentsBudget = 3000

// rfcRecordBudget bounds the record that replaces a shipped RFC.
const rfcRecordBudget = 8192

// pointerDocs are the developer documents whose pointers must resolve.
// Implemented RFCs join them in checkedDocs. The public docs site, the
// changelog and proposals for unbuilt work are not checked.
var pointerDocs = []string{
	"AGENTS.md",
	"CONTRIBUTING.md",
	".agents/skills/logchef-dev/SKILL.md",
	"dev/README.md",
	"dev/e2e/README.md",
	"dev/gallery/README.md",
	"frontend/src/i18n/README.md",
	"internal/clickhouse/README.md",
}

var (
	codeSpan     = regexp.MustCompile("`([^`\n]+)`")
	markdownLink = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	lineSuffix   = regexp.MustCompile(`:\d+(-\d+)?$`)
	testName     = regexp.MustCompile(`^Test[A-Z][A-Za-z0-9_]*$`)
	testFunc     = regexp.MustCompile(`(?m)^func (Test[A-Z][A-Za-z0-9_]*)\(`)
	justRecipe   = regexp.MustCompile(`(?m)^([a-z][a-z0-9-]*)(?: [^:\n]*)?:(?:[^=]|$)`)
	justCall     = regexp.MustCompile(`(?m)(?:^\s*|&& |` + "`" + `)just ([a-z][a-z0-9-]+)`)
	heading      = regexp.MustCompile(`(?m)^#{1,6} +(.+?)\s*$`)
	statusLine   = regexp.MustCompile(`(?m)^Status: (.+)$`)
)

func read(t *testing.T, rel string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func exists(rel string) bool {
	_, err := os.Stat(filepath.Join(root, rel))
	return err == nil
}

// rfcStatus returns the status word of an RFC and whether it is a record of
// shipped work.
func rfcStatus(body string) (status string, shipped bool) {
	head, _, _ := strings.Cut(body, "\n## ")
	m := statusLine.FindStringSubmatch(head)
	if m == nil {
		return "", false
	}
	return m[1], strings.HasPrefix(m[1], "Implemented") || strings.HasPrefix(m[1], "Partly implemented")
}

func rfcFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, "rfcs", "*.md"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no RFCs found: %v", err)
	}
	for i, f := range files {
		files[i] = "rfcs/" + filepath.Base(f)
	}
	return files
}

func checkedDocs(t *testing.T) []string {
	t.Helper()
	docs := slices.Clone(pointerDocs)
	for _, rfc := range rfcFiles(t) {
		if _, shipped := rfcStatus(read(t, rfc)); shipped {
			docs = append(docs, rfc)
		}
	}
	return docs
}

// AGENTS.md is loaded into every session, so it holds only what no check can
// hold. CLAUDE.md is a link to it, so the two cannot drift.
func TestAgentInstructionsStaySmall(t *testing.T) {
	if size := len(read(t, "AGENTS.md")); size > agentsBudget {
		t.Errorf("AGENTS.md is %d bytes, over the budget of %d: turn a rule into a check or delete it, do not raise the budget", size, agentsBudget)
	}
	if target, err := os.Readlink(filepath.Join(root, "CLAUDE.md")); err != nil || target != "AGENTS.md" {
		t.Errorf("CLAUDE.md must be a symlink to AGENTS.md, got %q (%v)", target, err)
	}
}

// An RFC is the full text of a proposal until its feature ships. Then the code
// is the source of truth, and the RFC shrinks to a record of what no code
// states: the decisions, the reasons, and what was left out.
func TestShippedRFCIsAShortRecord(t *testing.T) {
	known := []string{"Draft", "Proposed", "Accepted", "Implemented", "Partly implemented"}
	for _, rfc := range rfcFiles(t) {
		body := read(t, rfc)
		status, shipped := rfcStatus(body)
		if !slices.ContainsFunc(known, func(k string) bool { return strings.HasPrefix(status, k) }) {
			t.Errorf("%s: status %q must start with one of %v", rfc, status, known)
		}
		if !shipped {
			continue
		}
		if len(body) > rfcRecordBudget {
			t.Errorf("%s: a shipped RFC is a record of at most %d bytes, this one has %d", rfc, rfcRecordBudget, len(body))
		}
		for _, part := range []string{"git show ", "## Decisions", "## Source of truth"} {
			if !strings.Contains(body, part) {
				t.Errorf("%s: a shipped RFC needs %q", rfc, part)
			}
		}
	}
}

// A document that names a file, a just recipe, a test or a heading must name
// one that exists.
func TestDocPointersResolve(t *testing.T) {
	recipes := map[string]bool{}
	for _, m := range justRecipe.FindAllStringSubmatch(read(t, "Justfile"), -1) {
		recipes[m[1]] = true
	}
	tests := goTestNames(t)
	topLevel := map[string]bool{}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			topLevel[e.Name()] = true
		}
	}

	for _, doc := range checkedDocs(t) {
		body := read(t, doc)
		for _, m := range codeSpan.FindAllStringSubmatch(body, -1) {
			span := m[1]
			if testName.MatchString(span) && !tests[span] {
				t.Errorf("%s: no test named %s", doc, span)
			}
			path := lineSuffix.ReplaceAllString(span, "")
			first, _, isPath := strings.Cut(path, "/")
			if !isPath || !topLevel[first] || strings.ContainsAny(path, " <>*{}$") {
				continue
			}
			if !exists(path) {
				t.Errorf("%s: `%s` does not exist", doc, span)
			}
		}
		for _, m := range justCall.FindAllStringSubmatch(body, -1) {
			if !recipes[m[1]] {
				t.Errorf("%s: the Justfile has no recipe %q", doc, m[1])
			}
		}
		for _, m := range markdownLink.FindAllStringSubmatch(body, -1) {
			target := m[1]
			if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			file, anchor, _ := strings.Cut(target, "#")
			linked := doc
			if file != "" {
				linked = filepath.ToSlash(filepath.Join(filepath.Dir(doc), file))
				if !exists(linked) {
					t.Errorf("%s: link target %s does not exist", doc, target)
					continue
				}
			}
			if anchor != "" && strings.HasSuffix(linked, ".md") && !slices.Contains(anchors(read(t, linked)), anchor) {
				t.Errorf("%s: %s has no heading for #%s", doc, linked, anchor)
			}
		}
	}
}

// anchors returns the GitHub anchor of every heading in a Markdown document.
func anchors(body string) []string {
	var out []string
	for _, m := range heading.FindAllStringSubmatch(body, -1) {
		slug := strings.Map(func(r rune) rune {
			switch {
			case r == ' ':
				return '-'
			case r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z':
				return r
			default:
				return -1
			}
		}, strings.ToLower(m[1]))
		out = append(out, slug)
	}
	return out
}

func goTestNames(t *testing.T) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for _, dir := range []string{"cmd", "deployment", "internal", "pkg"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return err
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, m := range testFunc.FindAllSubmatch(body, -1) {
				names[string(m[1])] = true
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return names
}

// Bun is the only JavaScript package manager here. A lockfile of another one
// means someone ran npm, yarn or pnpm, and its dependency versions are not
// the ones that CI installs from bun.lock.
func TestOnlyBunLockfiles(t *testing.T) {
	foreign := []string{"package-lock.json", "yarn.lock", "pnpm-lock.yaml"}
	skip := []string{"node_modules", "target", "dist", "bin", "coverage"}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (strings.HasPrefix(name, ".") || slices.Contains(skip, name)) {
				return filepath.SkipDir
			}
			return nil
		}
		if slices.Contains(foreign, name) {
			rel, _ := filepath.Rel(root, path)
			t.Errorf("%s: delete it and install with `bun install`", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The frontend's TypeScript is the native bridge, which ships a glibc binary.
// It cannot run on Alpine, so the image that builds the frontend must not be
// an Alpine one while the alias is in place.
func TestFrontendBuildImageRunsTheTypeScriptBridge(t *testing.T) {
	if !strings.Contains(read(t, "frontend/package.json"), "typescript-native-bridge") {
		return
	}
	stage := regexp.MustCompile(`(?m)^FROM (\S+) AS frontend-builder$`).FindStringSubmatch(read(t, "Dockerfile"))
	if stage == nil {
		t.Fatal("the Dockerfile has no frontend-builder stage")
	}
	if strings.Contains(stage[1], "alpine") {
		t.Errorf("frontend-builder uses %s: typescript-native-bridge needs glibc, use a Debian image", stage[1])
	}
}
