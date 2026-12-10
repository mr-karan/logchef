package helm_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v3"

	logchefcfg "github.com/mr-karan/logchef/internal/config"
)

type manifest struct {
	Kind     string `yaml:"kind" json:"kind"`
	Metadata struct {
		Name   string            `yaml:"name" json:"name"`
		Labels map[string]string `yaml:"labels" json:"labels"`
	} `yaml:"metadata" json:"metadata"`
	Spec       map[string]any    `yaml:"spec" json:"spec"`
	Data       map[string]string `yaml:"data" json:"data"`
	StringData map[string]string `yaml:"stringData" json:"stringData"`
}

func helmCommand(t *testing.T, args []string, values string) ([]byte, error) {
	t.Helper()
	binary := os.Getenv("HELM_BIN")
	if binary == "" {
		var err error
		binary, err = exec.LookPath("helm")
		if err != nil {
			t.Skip("Helm is required; set HELM_BIN or install Helm")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Stdin = strings.NewReader(values)
	return cmd.CombinedOutput()
}

func render(t *testing.T, release, values string) []manifest {
	t.Helper()
	args := []string{"template", release, ".", "--set", "logchef.auth.existingSecret=test-api-token", "--set", "dex.enabled=false", "-f", "-"}
	output, err := helmCommand(t, args, values)
	if err != nil {
		t.Fatalf("render chart: %v\n%s", err, output)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(output))
	var manifests []manifest
	for {
		var item manifest
		if err := decoder.Decode(&item); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("decode chart: %v", err)
		}
		if item.Kind != "" {
			manifests = append(manifests, item)
		}
	}
	return manifests
}

func find(t *testing.T, manifests []manifest, kind, component string) manifest {
	t.Helper()
	for _, item := range manifests {
		if item.Kind == kind && item.Metadata.Labels["app.kubernetes.io/component"] == component {
			return item
		}
	}
	t.Fatalf("missing %s for %s", kind, component)
	return manifest{}
}

func jsonSpec(t *testing.T, item manifest) string {
	t.Helper()
	data, err := json.Marshal(item.Spec)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestHelmPortsConfigAndStrategies(t *testing.T) {
	values := `logchef:
  service:
    port: 8080
  config:
    server:
      public_url: https://logs.example.com
      secure_cookie: false
      trusted_proxies: [10.0.0.0/8]
    query:
      timeout: 7s
    auth:
      oauth:
        enabled: true
        clients:
          - id: test
            name: 'Quotes " and Unicode café'
            redirect_uris: [https://example.com/callback]
`
	manifests := render(t, "ports", values)
	deployment := jsonSpec(t, find(t, manifests, "Deployment", "logchef"))
	for _, expected := range []string{`"type":"Recreate"`, `"containerPort":8125`} {
		if !strings.Contains(deployment, expected) {
			t.Errorf("deployment lacks %s", expected)
		}
	}
	service := jsonSpec(t, find(t, manifests, "Service", "logchef"))
	if !strings.Contains(service, `"port":8080`) || !strings.Contains(service, `"targetPort":"http"`) {
		t.Error("service port override did not preserve the named listener target")
	}
	var config struct {
		Server struct {
			PublicURL      string   `toml:"public_url"`
			SecureCookie   bool     `toml:"secure_cookie"`
			TrustedProxies []string `toml:"trusted_proxies"`
		}
		Query struct{ Timeout string }
		Auth  struct {
			OAuth struct {
				Enabled bool
				Clients []struct {
					ID           string
					Name         string
					RedirectURIs []string `toml:"redirect_uris"`
				}
			}
		}
	}
	if err := toml.Unmarshal([]byte(find(t, manifests, "Secret", "logchef").StringData["config.toml"]), &config); err != nil {
		t.Fatal(err)
	}
	if config.Server.PublicURL != "https://logs.example.com" || config.Server.SecureCookie || len(config.Server.TrustedProxies) != 1 || config.Query.Timeout != "7s" {
		t.Errorf("configuration overrides lost: %+v", config)
	}
	if !config.Auth.OAuth.Enabled || len(config.Auth.OAuth.Clients) != 1 || config.Auth.OAuth.Clients[0].Name != `Quotes " and Unicode café` {
		t.Error("nested tables or escaped strings did not round-trip")
	}
	postgres := render(t, "postgres", "logchef:\n  replicaCount: 2\n  persistence:\n    enabled: false\n  config:\n    database:\n      driver: postgres\n    postgres:\n      dsn: postgres://example.invalid/logchef\n")
	if !strings.Contains(jsonSpec(t, find(t, postgres, "Deployment", "logchef")), `"type":"RollingUpdate"`) {
		t.Error("Postgres should use RollingUpdate")
	}
}

func TestHelmClickHouseNetworksAndNames(t *testing.T) {
	values := "fullnameOverride: " + strings.Repeat("x", 63) + "\nclickhouse:\n  serviceName: custom-clickhouse\n  allowFrom: [10.0.0.0/8, 192.168.0.0/16]\n"
	manifests := render(t, "names", values)
	seen := map[string]bool{}
	for _, item := range manifests {
		key := item.Kind + "/" + item.Metadata.Name
		if seen[key] {
			t.Errorf("duplicate resource %s", key)
		}
		seen[key] = true
		if item.Kind == "Service" && len(item.Metadata.Name) > 63 {
			t.Errorf("Service name too long: %s", item.Metadata.Name)
		}
	}
	chi := jsonSpec(t, find(t, manifests, "ClickHouseInstallation", "clickhouse"))
	for _, expected := range []string{"10.0.0.0/8", "192.168.0.0/16", `"generateName":"custom-clickhouse"`} {
		if !strings.Contains(chi, expected) {
			t.Errorf("ClickHouse lacks %s", expected)
		}
	}
	job := find(t, manifests, "Job", "clickhouse")
	if !strings.Contains(jsonSpec(t, job), `"value":"custom-clickhouse"`) {
		t.Error("schema Job targets a different Service")
	}
	updated := render(t, "names", values+"  schemaJobRevision: '999'\n")
	if job.Metadata.Name == find(t, updated, "Job", "clickhouse").Metadata.Name {
		t.Error("schema revision did not change the Job name")
	}
	if find(t, render(t, "first", ""), "ClickHouseInstallation", "clickhouse").Metadata.Name == find(t, render(t, "second", ""), "ClickHouseInstallation", "clickhouse").Metadata.Name {
		t.Error("different releases share a ClickHouseInstallation")
	}
}

func TestHelmDexPersistentAndSharedStorage(t *testing.T) {
	// --set takes precedence over values files, so invoke Helm directly for Dex.
	values := `logchef:
  auth:
    existingSecret: test-api-token
  oidc:
    existingSecret: test-oidc-client
dex:
  connectors:
    - type: oidc
      id: example
      name: Example
      config:
        issuer: https://idp.example.com
        clientID: test
`
	for _, storage := range []string{"", "  replicaCount: 2\n  storage:\n    type: postgres\n    config:\n      host: database.example.com\n"} {
		output, err := helmCommand(t, []string{"template", "dex", ".", "-f", "-"}, values+storage)
		if err != nil {
			t.Fatalf("Dex render: %v\n%s", err, output)
		}
		if storage == "" {
			if !bytes.Contains(output, []byte("kind: PersistentVolumeClaim")) || !bytes.Contains(output, []byte("claimName: dex-logchef-dex-data")) || bytes.Contains(output, []byte("emptyDir")) {
				t.Error("Dex SQLite must use persistent storage")
			}
		} else if bytes.Contains(output, []byte("name: dex-logchef-dex-data")) {
			t.Error("external Dex storage should not create a SQLite PVC")
		}
		if !bytes.Contains(output, []byte("secretEnv: LOGCHEF_CLIENT_SECRET")) || !bytes.Contains(output, []byte("name: LOGCHEF_OIDC__CLIENT_SECRET")) {
			t.Error("Dex and Logchef must use the same external OIDC client credential")
		}
	}
	for _, invalid := range []string{"  replicaCount: 2\n", "  persistence:\n    enabled: false\n"} {
		if _, err := helmCommand(t, []string{"template", "dex", ".", "-f", "-"}, values+invalid); err == nil {
			t.Error("Dex accepted unsafe SQLite storage settings")
		}
	}
	output, err := helmCommand(t, []string{"template", "dex", ".", "-f", "-"}, values+"fullnameOverride: "+strings.Repeat("x", 63)+"\n")
	if err != nil {
		t.Fatalf("long Dex name: %v", err)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(output))
	services := map[string]bool{}
	for {
		var item manifest
		if err := decoder.Decode(&item); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if item.Kind == "Service" {
			if services[item.Metadata.Name] || len(item.Metadata.Name) > 63 {
				t.Errorf("invalid or duplicate Service name: %s", item.Metadata.Name)
			}
			services[item.Metadata.Name] = true
		}
	}
}

func TestHelmValidationAndSecurityContexts(t *testing.T) {
	for name, values := range map[string]string{
		"SQLite replicas": "logchef:\n  replicaCount: 2\n",
		"empty networks":  "clickhouse:\n  allowFrom: []\n",
		"invalid port":    "logchef:\n  service:\n    port: 0\n",
	} {
		t.Run(name, func(t *testing.T) {
			output, err := helmCommand(t, []string{"template", "invalid", ".", "--set", "logchef.auth.existingSecret=test-api-token", "--set", "dex.enabled=false", "-f", "-"}, values)
			if err == nil {
				t.Fatalf("invalid values accepted: %s", output)
			}
		})
	}
	output, err := helmCommand(t, []string{"template", "missing-secret", ".", "--set", "dex.enabled=false"}, "")
	if err == nil || !bytes.Contains(output, []byte("logchef.auth.existingSecret")) {
		t.Error("missing persistent API-token secret should fail with configuration guidance")
	}
	values := "logchef:\n  dataPermsInit:\n    enabled: false\n  podSecurityContext:\n    runAsNonRoot: true\n    seccompProfile:\n      type: RuntimeDefault\n  securityContext:\n    allowPrivilegeEscalation: false\n    capabilities:\n      drop: [ALL]\n"
	deployment := jsonSpec(t, find(t, render(t, "restricted", values), "Deployment", "logchef"))
	for _, expected := range []string{`"runAsNonRoot":true`, `"type":"RuntimeDefault"`, `"allowPrivilegeEscalation":false`, `"drop":["ALL"]`} {
		if !strings.Contains(deployment, expected) {
			t.Errorf("restricted settings lack %s", expected)
		}
	}
	if strings.Contains(deployment, "initContainers") {
		t.Error("root init container was not disabled")
	}
	zeroGroup := render(t, "zero-group", "logchef:\n  podSecurityContext:\n    fsGroup: 0\n")
	if !strings.Contains(jsonSpec(t, find(t, zeroGroup, "Deployment", "logchef")), "chown -R 0:0 /data") {
		t.Error("permissions init container ignored fsGroup zero")
	}
	output, err = helmCommand(t, []string{"template", "no-demo", ".", "--set", "logchef.auth.existingSecret=test-api-token"}, "")
	if err == nil || !bytes.Contains(output, []byte("No demo accounts are installed")) {
		t.Error("Dex should require an explicitly configured login provider")
	}
	first := render(t, "stable", "")
	second := render(t, "stable", "")
	if len(first) != len(second) {
		t.Fatal("offline render changed the resource count")
	}
	for i := range first {
		if first[i].Kind == "Secret" && first[i].Metadata.Name == "test-api-token" {
			t.Error("chart should not manage an externally supplied API-token Secret")
		}
		left, err := json.Marshal(first[i])
		if err != nil {
			t.Fatal(err)
		}
		right, err := json.Marshal(second[i])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(left, right) {
			t.Errorf("offline render changed %s", first[i].Metadata.Name)
		}
	}
}

func TestHelmCheckUpdates(t *testing.T) {
	for _, tc := range []struct {
		name, values string
		want         bool
	}{
		{"default", "{}\n", true},
		{"opt out", "logchef:\n  config:\n    server:\n      check_updates: false\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var config struct {
				Server struct {
					CheckUpdates *bool `toml:"check_updates"`
				}
			}
			secret := find(t, render(t, "updates", tc.values), "Secret", "logchef").StringData["config.toml"]
			if err := toml.Unmarshal([]byte(secret), &config); err != nil {
				t.Fatal(err)
			}
			if config.Server.CheckUpdates == nil || *config.Server.CheckUpdates != tc.want {
				t.Errorf("server.check_updates = %v, want %v\n%s", config.Server.CheckUpdates, tc.want, secret)
			}
		})
	}
	// Same fixture as render, so only the schema can reject the value.
	output, err := helmCommand(t, []string{"template", "bad", ".", "--set", "logchef.auth.existingSecret=test-api-token", "--set", "dex.enabled=false", "-f", "-"}, "logchef:\n  config:\n    server:\n      check_updates: \"no\"\n")
	if err == nil || !bytes.Contains(output, []byte("check_updates")) {
		t.Errorf("schema did not reject a string check_updates (error %v):\n%s", err, output)
	}
}

func decodeManifests(t *testing.T, output []byte) []manifest {
	t.Helper()
	decoder := yaml.NewDecoder(bytes.NewReader(output))
	var manifests []manifest
	for {
		var item manifest
		if err := decoder.Decode(&item); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("decode chart: %v", err)
		}
		if item.Kind != "" {
			manifests = append(manifests, item)
		}
	}
	return manifests
}

func findConfigMap(t *testing.T, manifests []manifest, name string) manifest {
	t.Helper()
	for _, item := range manifests {
		if item.Kind == "ConfigMap" && item.Metadata.Name == name {
			return item
		}
	}
	t.Fatalf("missing ConfigMap named %s", name)
	return manifest{}
}

func TestHelmFilesMatchDockerStarter(t *testing.T) {
	pairs := [][2]string{
		{"files/vector.toml", "../docker/vector.toml"},
		{"files/clickhouse/config.xml", "../docker/clickhouse/config.xml"},
		{"files/clickhouse/users-profile.xml", "../docker/clickhouse/users-profile.xml"},
	}
	for _, pair := range pairs {
		chartData, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatalf("read %s: %v", pair[0], err)
		}
		dockerData, err := os.ReadFile(pair[1])
		if err != nil {
			t.Fatalf("read %s: %v", pair[1], err)
		}
		if !bytes.Equal(chartData, dockerData) {
			t.Errorf("%s diverged from %s; keep Helm files/ synced with deployment/docker/", pair[0], pair[1])
		}
	}
}

func TestHelmOperatorDefaultUnchanged(t *testing.T) {
	// Normalized SHA-256 baselines captured from origin/dev before standalone mode was added
	// (ignoring only Chart.yaml helm.sh/chart and app.kubernetes.io/version labels).
	versionLabelRe := regexp.MustCompile(`(?m)(helm\.sh/chart:|app\.kubernetes\.io/version:).*`)
	cases := []struct {
		name     string
		args     []string
		wantHash string
	}{
		{
			name: "operator with Dex",
			args: []string{
				"template", "logchef", ".",
				"--set", "logchef.auth.existingSecret=test-api-token",
				"--set", "logchef.oidc.existingSecret=test-oidc-client",
				"--set", "dex.connectors[0].type=oidc",
				"--set", "dex.connectors[0].id=example",
				"--set", "dex.connectors[0].name=Example",
			},
			wantHash: "d6cd63fff41607c9d630356ac61894ed2dc5f171f58e62b2695dc16a9bf4f6cb",
		},
		{
			name: "operator with external OIDC",
			args: []string{
				"template", "logchef", ".",
				"--set", "logchef.auth.existingSecret=test-api-token",
				"--set", "dex.enabled=false",
				"--set", "logchef.config.oidc.provider_url=https://idp.example.com",
			},
			wantHash: "b0d371beba123a70f0e17c8526f07927229cddf3e3e47afc914676074a6479cf",
		},
	}
	// The baselines were rendered with the Helm version pinned in
	// .github/workflows/helm-tests.yml. Other versions format output differently,
	// so they only get the structural checks below.
	const baselineHelmVersion = "v3.19.0"
	versionOutput, err := helmCommand(t, []string{"version", "--short"}, "")
	if err != nil {
		t.Fatalf("helm version: %v\n%s", err, versionOutput)
	}
	helmVersion := strings.TrimSpace(string(versionOutput))
	checkHash := helmVersion == baselineHelmVersion || strings.HasPrefix(helmVersion, baselineHelmVersion+"+")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			output, err := helmCommand(t, tc.args, "")
			if err != nil {
				t.Fatalf("render operator default: %v\n%s", err, output)
			}
			if checkHash {
				norm := versionLabelRe.ReplaceAll(output, []byte("$1 <version>"))
				sum := sha256.Sum256(norm)
				got := hex.EncodeToString(sum[:])
				if got != tc.wantHash {
					t.Errorf("operator render changed vs origin/dev baseline: got %s, want %s", got, tc.wantHash)
				}
			} else {
				t.Logf("skipping render hash: baselines use Helm %s, found %s", baselineHelmVersion, helmVersion)
			}
			manifests := decodeManifests(t, output)
			find(t, manifests, "ClickHouseInstallation", "clickhouse")
			for _, item := range manifests {
				if item.Kind == "StatefulSet" {
					t.Errorf("operator mode unexpectedly rendered StatefulSet %s", item.Metadata.Name)
				}
				if item.Metadata.Labels["app.kubernetes.io/component"] == "vector" {
					t.Errorf("operator mode unexpectedly rendered vector resource %s/%s", item.Kind, item.Metadata.Name)
				}
			}
		})
	}
}

func TestHelmStandalonePreset(t *testing.T) {
	if output, err := helmCommand(t, []string{"lint", ".", "--strict", "-f", "values-standalone.yaml"}, ""); err != nil {
		t.Fatalf("helm lint standalone: %v\n%s", err, output)
	}

	output, err := helmCommand(t, []string{"template", "standalone", ".", "-f", "values-standalone.yaml"}, "")
	if err != nil {
		t.Fatalf("render standalone preset: %v\n%s", err, output)
	}
	manifests := decodeManifests(t, output)

	for _, item := range manifests {
		if item.Kind == "ClickHouseInstallation" {
			t.Fatalf("standalone preset must not render Altinity ClickHouseInstallation CRD")
		}
		if item.Metadata.Labels["app.kubernetes.io/component"] == "dex" {
			t.Fatalf("standalone preset must not render Dex resource %s/%s", item.Kind, item.Metadata.Name)
		}
	}

	// ClickHouse StatefulSet + Service + ConfigMap (26.8 settings, no leading blank line in XML).
	sts := jsonSpec(t, find(t, manifests, "StatefulSet", "clickhouse"))
	for _, want := range []string{
		`"replicas":1`,
		`"serviceName":"clickhouse-standalone-logchef"`,
		`"name":"CLICKHOUSE_USER"`,
		`"name":"CLICKHOUSE_PASSWORD"`,
		`"name":"logchef-secrets"`,
		`"key":"clickhouse-user"`,
		`"key":"clickhouse-password"`,
		`"/etc/clickhouse-server/config.d/logchef.xml"`,
		`"/etc/clickhouse-server/users.d/logchef-profile.xml"`,
	} {
		if !strings.Contains(sts, want) {
			t.Errorf("ClickHouse StatefulSet lacks %s", want)
		}
	}
	chSvc := find(t, manifests, "Service", "clickhouse")
	if chSvc.Metadata.Name != "clickhouse-standalone-logchef" {
		t.Errorf("ClickHouse Service name = %q, want clickhouse-standalone-logchef", chSvc.Metadata.Name)
	}
	chCM := findConfigMap(t, manifests, "standalone-logchef-clickhouse-config")
	if !strings.HasPrefix(chCM.Data["users-profile.xml"], "<?xml version=\"1.0\"?>") {
		t.Errorf("users-profile.xml must start with XML declaration, got %q", chCM.Data["users-profile.xml"][:min(40, len(chCM.Data["users-profile.xml"]))])
	}
	for _, want := range []string{
		"<max_server_memory_usage_to_ram_ratio>0.80</max_server_memory_usage_to_ram_ratio>",
		"<background_pool_size>4</background_pool_size>",
		"<index_mark_cache_size>134217728</index_mark_cache_size>",
		"<number_of_free_entries_in_pool_to_execute_mutation>4</number_of_free_entries_in_pool_to_execute_mutation>",
	} {
		if !strings.Contains(chCM.Data["config.xml"], want) {
			t.Errorf("ClickHouse config.xml lacks %s", want)
		}
	}

	// Schema ConfigMap (10-column OTEL DDL) + authenticated Job.
	schemaCM := findConfigMap(t, manifests, "standalone-logchef-clickhouse-schema")
	ddl := schemaCM.Data["01-logchef.sql"]
	for _, want := range []string{
		"trace_id String CODEC(ZSTD(1))",
		"span_id String CODEC(ZSTD(1))",
		"trace_flags UInt32 CODEC(ZSTD(1))",
		"INDEX idx_trace_id trace_id TYPE bloom_filter(0.001) GRANULARITY 1",
		"INDEX idx_body body TYPE text(tokenizer = splitByNonAlpha)",
		"TTL toDateTime(timestamp) + INTERVAL 30 DAY",
		"ttl_only_drop_parts = 1",
	} {
		if !strings.Contains(ddl, want) {
			t.Errorf("standalone schema DDL lacks %s\n%s", want, ddl)
		}
	}
	job := find(t, manifests, "Job", "clickhouse")
	jobSpec := jsonSpec(t, job)
	for _, want := range []string{
		`"value":"clickhouse-standalone-logchef"`,
		`"name":"CLICKHOUSE_USER"`,
		`"name":"CLICKHOUSE_PASSWORD"`,
		`--user \"${CLICKHOUSE_USER}\"`,
		`--password \"${CLICKHOUSE_PASSWORD}\"`,
	} {
		if !strings.Contains(jobSpec, want) {
			t.Errorf("standalone schema Job lacks %s", want)
		}
	}

	// TTL override updates DDL and rotates Job name hash.
	ttlOut, err := helmCommand(t, []string{"template", "standalone", ".", "-f", "values-standalone.yaml", "--set", "clickhouse.ttlDays=14"}, "")
	if err != nil {
		t.Fatalf("render ttlDays=14: %v\n%s", err, ttlOut)
	}
	ttlManifests := decodeManifests(t, ttlOut)
	if !strings.Contains(findConfigMap(t, ttlManifests, "standalone-logchef-clickhouse-schema").Data["01-logchef.sql"], "INTERVAL 14 DAY") {
		t.Error("clickhouse.ttlDays=14 did not update standalone DDL TTL")
	}
	if find(t, ttlManifests, "Job", "clickhouse").Metadata.Name == job.Metadata.Name {
		t.Error("changing clickhouse.ttlDays should produce a new schema Job name")
	}

	// Logchef Secret (config.toml without [oidc]) + Provisioning ConfigMap parse cleanly via internal/config.Load.
	configTOML := find(t, manifests, "Secret", "logchef").StringData["config.toml"]
	if strings.Contains(configTOML, `["oidc"]`) || strings.Contains(configTOML, "provider_url") {
		t.Errorf("standalone config.toml must omit [oidc] when Dex and OIDC are disabled:\n%s", configTOML)
	}
	provTOML := findConfigMap(t, manifests, "standalone-logchef-provisioning").Data["provisioning.toml"]
	tmpDir := t.TempDir()
	provPath := filepath.Join(tmpDir, "provisioning.toml")
	cfgPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(provPath, []byte(provTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	patchedCfg := strings.ReplaceAll(configTOML, "/etc/logchef/provisioning.toml", provPath)
	if err := os.WriteFile(cfgPath, []byte(patchedCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOGCHEF_AUTH__API_TOKEN_SECRET", strings.Repeat("a", 64))
	t.Setenv("LOGCHEF_AUTH__LOCAL__ADMIN_PASSWORD", "test-password-123")
	t.Setenv("LOGCHEF_CH_PASSWORD", "test-ch-password")
	loaded, err := logchefcfg.Load(cfgPath)
	if err != nil {
		t.Fatalf("Logchef config.Load rejected rendered standalone config/provisioning: %v\nconfig.toml:\n%s\nprovisioning.toml:\n%s", err, configTOML, provTOML)
	}
	if !loaded.Auth.Local.Enabled || loaded.Auth.Local.AdminEmail != "admin@logchef.local" {
		t.Errorf("unexpected local auth config: %+v", loaded.Auth.Local)
	}
	if loaded.OIDC.ProviderURL != "" {
		t.Errorf("expected empty OIDC provider_url in standalone mode, got %q", loaded.OIDC.ProviderURL)
	}
	if len(loaded.Provisioning.Sources) != 1 || loaded.Provisioning.Sources[0].Name != "Logs" || loaded.Provisioning.Sources[0].SecretRef != "LOGCHEF_CH_PASSWORD" {
		t.Errorf("unexpected provisioned sources: %+v", loaded.Provisioning.Sources)
	}
	chConn, err := loaded.Provisioning.Sources[0].ClickHouseConnection()
	if err != nil || chConn.Host != "clickhouse-standalone-logchef:9000" || chConn.Username != "logchef" {
		t.Errorf("unexpected provisioned ClickHouse connection: conn=%+v err=%v", chConn, err)
	}
	if len(loaded.Provisioning.Teams) != 1 || loaded.Provisioning.Teams[0].Name != "Default" || len(loaded.Provisioning.Teams[0].Members) != 1 || loaded.Provisioning.Teams[0].Members[0].Email != "admin@logchef.local" {
		t.Errorf("unexpected provisioned teams: %+v", loaded.Provisioning.Teams)
	}

	// Logchef Deployment wires API token, local admin password, CH password, and provisioning mount.
	lcDeploy := jsonSpec(t, find(t, manifests, "Deployment", "logchef"))
	for _, want := range []string{
		`"name":"LOGCHEF_AUTH__API_TOKEN_SECRET"`,
		`"name":"LOGCHEF_AUTH__LOCAL__ADMIN_PASSWORD"`,
		`"key":"admin-password"`,
		`"name":"LOGCHEF_CH_PASSWORD"`,
		`"key":"clickhouse-password"`,
		`"/etc/logchef/provisioning.toml"`,
	} {
		if !strings.Contains(lcDeploy, want) {
			t.Errorf("Logchef Deployment lacks %s", want)
		}
	}

	// Vector ConfigMap, Deployment, and Service.
	vecCM := findConfigMap(t, manifests, "standalone-logchef-vector-config")
	if !strings.Contains(vecCM.Data["vector.toml"], `endpoint = "http://clickhouse-standalone-logchef:8123"`) {
		t.Error("Vector ConfigMap did not point ClickHouse sink at the release ClickHouse Service")
	}
	if strings.Contains(vecCM.Data["vector.toml"], `endpoint = "http://clickhouse:8123"`) {
		t.Error("Vector ConfigMap still contains unrewritten Compose ClickHouse endpoint")
	}
	vecDeploy := jsonSpec(t, find(t, manifests, "Deployment", "vector"))
	for _, want := range []string{
		`"type":"RollingUpdate"`,
		`"emptyDir":{}`,
		`"/var/lib/vector"`,
		`"name":"VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION"`,
		`"name":"CLICKHOUSE_USER"`,
		`"name":"CLICKHOUSE_PASSWORD"`,
		`"name":"logchef-secrets"`,
		`/dev/tcp/127.0.0.1/8686`,
	} {
		if !strings.Contains(vecDeploy, want) {
			t.Errorf("Vector Deployment lacks %s", want)
		}
	}
	vecSvc := jsonSpec(t, find(t, manifests, "Service", "vector"))
	for _, want := range []string{`"port":4317`, `"port":4318`, `"port":8080`, `"port":5514`, `"protocol":"UDP"`} {
		if !strings.Contains(vecSvc, want) {
			t.Errorf("Vector Service lacks %s", want)
		}
	}

	// Vector persistence: Recreate strategy with PVC, and multi-replica guard unless RWX.
	persistOut, err := helmCommand(t, []string{"template", "standalone", ".", "-f", "values-standalone.yaml", "--set", "vector.persistence.enabled=true"}, "")
	if err != nil {
		t.Fatalf("render vector persistence: %v\n%s", err, persistOut)
	}
	persistManifests := decodeManifests(t, persistOut)
	find(t, persistManifests, "PersistentVolumeClaim", "vector")
	persistDeploy := jsonSpec(t, find(t, persistManifests, "Deployment", "vector"))
	for _, want := range []string{`"type":"Recreate"`, `"claimName":"standalone-logchef-vector-data"`} {
		if !strings.Contains(persistDeploy, want) {
			t.Errorf("persistent Vector Deployment lacks %s", want)
		}
	}
	if strings.Contains(persistDeploy, `"emptyDir"`) {
		t.Error("persistent Vector Deployment should mount PVC, not emptyDir")
	}
	if rwxOut, err := helmCommand(t, []string{
		"template", "standalone", ".", "-f", "values-standalone.yaml",
		"--set", "vector.persistence.enabled=true",
		"--set", "vector.replicaCount=2",
		"--set", "vector.persistence.accessModes={ReadWriteMany}",
	}, ""); err != nil {
		t.Fatalf("Vector persistence with ReadWriteMany and 2 replicas should succeed: %v\n%s", err, rwxOut)
	}

	// Validation guards for standalone mode & schema.
	for name, args := range map[string][]string{
		"standalone missing clickhouse auth secret": {"template", "bad", ".", "-f", "values-standalone.yaml", "--set", "clickhouse.auth.existingSecret="},
		"localAuth missing admin password secret":   {"template", "bad", ".", "-f", "values-standalone.yaml", "--set", "logchef.localAuth.existingSecret="},
		"vector RWO persistence with 2 replicas":    {"template", "bad", ".", "-f", "values-standalone.yaml", "--set", "vector.persistence.enabled=true", "--set", "vector.replicaCount=2"},
		"invalid clickhouse mode":                   {"template", "bad", ".", "-f", "values-standalone.yaml", "--set", "clickhouse.mode=bogus"},
		"zero ttlDays":                              {"template", "bad", ".", "-f", "values-standalone.yaml", "--set", "clickhouse.ttlDays=0"},
	} {
		t.Run(name, func(t *testing.T) {
			if out, err := helmCommand(t, args, ""); err == nil {
				t.Fatalf("expected failure for %s, got:\n%s", name, out)
			}
		})
	}
}
