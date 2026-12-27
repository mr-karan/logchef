package postgres_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mr-karan/logchef/internal/store/postgres/postgrestest"
	"github.com/mr-karan/logchef/internal/store/storetest"
)

// TestAlertInstancesUpgrade applies every migration before add_alert_instances
// and records them as applied, seeds alert history, then lets postgres.New run
// the remaining migrations through the production runner.
func TestAlertInstancesUpgrade(t *testing.T) {
	dsn := postgrestest.EmptyDSN(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	const alertInstancesVersion = 17
	if _, err := conn.Exec(ctx, `CREATE TABLE schema_migrations (
		version BIGINT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range upMigrationsBefore(t, alertInstancesVersion) {
		if _, err := conn.Exec(ctx, readMigration(t, name)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations (version) SELECT generate_series(1, $1::bigint)`, alertInstancesVersion-1); err != nil {
		t.Fatal(err)
	}
	for _, query := range storetest.AlertInstancesUpgradeSeed {
		if _, err := conn.Exec(ctx, query); err != nil {
			t.Fatalf("seed: %v\n%s", err, query)
		}
	}

	storetest.CheckAlertInstancesUpgrade(t, opener(dsn)(t))
}

// TestAlertJobsUpgrade applies every migration before add_alert_evaluate_jobs
// and records them as applied, seeds alerts, then lets postgres.New run the
// remaining migrations through the production runner.
func TestAlertJobsUpgrade(t *testing.T) {
	dsn := postgrestest.EmptyDSN(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	const alertJobsVersion = 22
	if _, err := conn.Exec(ctx, `CREATE TABLE schema_migrations (
		version BIGINT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range upMigrationsBefore(t, alertJobsVersion) {
		if _, err := conn.Exec(ctx, readMigration(t, name)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations (version) SELECT generate_series(1, $1::bigint)`, alertJobsVersion-1); err != nil {
		t.Fatal(err)
	}
	for _, query := range storetest.AlertJobsUpgradeSeed {
		if _, err := conn.Exec(ctx, query); err != nil {
			t.Fatalf("seed: %v\n%s", err, query)
		}
	}

	storetest.CheckAlertJobsUpgrade(t, opener(dsn)(t))
}

// TestAlertDestinationsUpgrade applies every migration before
// add_notification_destinations and records them as applied, seeds rule
// targets, then lets postgres.New run the remaining migrations.
func TestAlertDestinationsUpgrade(t *testing.T) {
	dsn := postgrestest.EmptyDSN(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	const alertDestinationsVersion = 24
	if _, err := conn.Exec(ctx, `CREATE TABLE schema_migrations (
		version BIGINT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range upMigrationsBefore(t, alertDestinationsVersion) {
		if _, err := conn.Exec(ctx, readMigration(t, name)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations (version) SELECT generate_series(1, $1::bigint)`, alertDestinationsVersion-1); err != nil {
		t.Fatal(err)
	}
	for _, query := range storetest.AlertDestinationsUpgradeSeed {
		if _, err := conn.Exec(ctx, query); err != nil {
			t.Fatalf("seed: %v\n%s", err, query)
		}
	}

	storetest.CheckAlertDestinationsUpgrade(t, opener(dsn)(t))
}

// TestAlertDeliveriesUpgrade applies every migration before
// add_notification_deliveries and records them as applied, seeds open
// episodes with delivery bookkeeping, then lets postgres.New run the
// remaining migrations.
func TestAlertDeliveriesUpgrade(t *testing.T) {
	dsn := postgrestest.EmptyDSN(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	const alertDeliveriesVersion = 29
	if _, err := conn.Exec(ctx, `CREATE TABLE schema_migrations (
		version BIGINT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range upMigrationsBefore(t, alertDeliveriesVersion) {
		if _, err := conn.Exec(ctx, readMigration(t, name)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations (version) SELECT generate_series(1, $1::bigint)`, alertDeliveriesVersion-1); err != nil {
		t.Fatal(err)
	}
	for _, query := range storetest.AlertDeliveriesUpgradeSeed {
		if _, err := conn.Exec(ctx, query); err != nil {
			t.Fatalf("seed: %v\n%s", err, query)
		}
	}

	storetest.CheckAlertDeliveriesUpgrade(t, opener(dsn)(t))
}

// TestReportOwnerRecipientsUpgrade applies every migration before
// add_report_owner_recipients and records them as applied, seeds reports,
// then lets postgres.New run the rest (RFC 0008 unit R8).
func TestReportOwnerRecipientsUpgrade(t *testing.T) {
	dsn := postgrestest.EmptyDSN(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	const version = 30
	if _, err := conn.Exec(ctx, `CREATE TABLE schema_migrations (
		version BIGINT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range upMigrationsBefore(t, version) {
		if _, err := conn.Exec(ctx, readMigration(t, name)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations (version) SELECT generate_series(1, $1::bigint)`, version-1); err != nil {
		t.Fatal(err)
	}
	for _, query := range storetest.ReportOwnerRecipientsSeed {
		if _, err := conn.Exec(ctx, query); err != nil {
			t.Fatalf("seed: %v\n%s", err, query)
		}
	}
	storetest.CheckReportOwnerRecipients(t, opener(dsn)(t))

	// The statement adds nothing when it runs again.
	if _, err := conn.Exec(ctx, readMigration(t, "000030_add_report_owner_recipients.up.sql")); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM report_recipients`).Scan(&n); err != nil || n != 2 {
		t.Errorf("recipient rows after a second run = %d, %v; want 2", n, err)
	}
}

// TestReportExternalSettingsUpgrade applies every migration before
// add_report_external_settings and records them as applied, seeds a
// setting, then lets postgres.New run the rest (RFC 0008 unit R9).
func TestReportExternalSettingsUpgrade(t *testing.T) {
	dsn := postgrestest.EmptyDSN(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	const version = 31
	if _, err := conn.Exec(ctx, `CREATE TABLE schema_migrations (
		version BIGINT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range upMigrationsBefore(t, version) {
		if _, err := conn.Exec(ctx, readMigration(t, name)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations (version) SELECT generate_series(1, $1::bigint)`, version-1); err != nil {
		t.Fatal(err)
	}
	for _, query := range storetest.ReportExternalSettingsSeed {
		if _, err := conn.Exec(ctx, query); err != nil {
			t.Fatalf("seed: %v\n%s", err, query)
		}
	}
	storetest.CheckReportExternalSettings(t, opener(dsn)(t))

	// The statement adds nothing when it runs again. Later migrations add
	// settings of their own, so compare with the count before the rerun.
	countSettings := func() int {
		var n int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM system_settings`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := countSettings()
	if _, err := conn.Exec(ctx, readMigration(t, "000031_add_report_external_settings.up.sql")); err != nil {
		t.Fatal(err)
	}
	if n := countSettings(); n != before {
		t.Errorf("settings after a second run = %d; want %d", n, before)
	}
}

// TestReportExternalSettingsLeaveAnEmptyTable: a fresh database is seeded
// at first boot, which skips a table that has rows, so the migration adds
// no rows to an empty table.
func TestReportExternalSettingsLeaveAnEmptyTable(t *testing.T) {
	dsn := postgrestest.EmptyDSN(t)
	s := opener(dsn)(t)
	settings, err := s.ListSettings(context.Background())
	if err != nil || len(settings) != 0 {
		t.Errorf("settings after migrating a fresh database = %+v, %v; want none", settings, err)
	}
}

// TestAIModelUpgrade applies every migration before move_ai_model_off_gpt4o
// and records them as applied, seeds AI settings, then lets postgres.New run
// the rest.
func TestAIModelUpgrade(t *testing.T) {
	const version = 34
	ctx := context.Background()
	// Every case starts from the same schema: migrate it once and copy it.
	template := postgrestest.EmptyDSN(t)
	conn, err := pgx.Connect(ctx, template)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, `CREATE TABLE schema_migrations (
		version BIGINT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range upMigrationsBefore(t, version) {
		if _, err := conn.Exec(ctx, readMigration(t, name)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations (version) SELECT generate_series(1, $1::bigint)`, version-1); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for _, c := range storetest.AIModelUpgradeCases {
		t.Run(c.Name, func(t *testing.T) {
			dsn := postgrestest.CloneDSN(t, template)
			ctx := context.Background()
			conn, err := pgx.Connect(ctx, dsn)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			defer func() { _ = conn.Close(ctx) }()
			for _, query := range c.Seed {
				if _, err := conn.Exec(ctx, query); err != nil {
					t.Fatalf("seed: %v\n%s", err, query)
				}
			}
			storetest.CheckAIModelUpgrade(t, opener(dsn)(t), c)
		})
	}
}
