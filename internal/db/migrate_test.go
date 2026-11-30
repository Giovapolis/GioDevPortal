package db

import (
	"database/sql"
	"strings"
	"testing"
)

const ts = "2026-01-01T00:00:00Z"

func openMigrated(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := Migrate(conn); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return conn
}

func mustExec(t *testing.T, conn *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

// seedParents inserts the rows that the child tables need to satisfy their
// foreign keys.
func seedParents(t *testing.T, conn *sql.DB) {
	t.Helper()
	mustExec(t, conn, `INSERT INTO users (name, email, password_hash, role, created_at, updated_at)
		VALUES ('Admin', 'a@example.com', 'x', 'admin', ?, ?)`, ts, ts)
	mustExec(t, conn, `INSERT INTO projects (name, client_id, currency, created_at, updated_at)
		VALUES ('Proyecto', 1, 'MXN', ?, ?)`, ts, ts)
}

func TestMigrateReachesLatestVersionCleanly(t *testing.T) {
	conn := openMigrated(t)

	var version int
	var dirty bool
	if err := conn.QueryRow(`SELECT version, dirty FROM schema_migrations`).Scan(&version, &dirty); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if dirty {
		t.Fatal("migration finished dirty")
	}
	if version != 4 {
		t.Fatalf("schema version = %d, want 4", version)
	}
}

// sql/schema.sql used to declare CHECK (status IN ('pending','paid')) for these
// tables while the handlers write 'approved'/'rejected'. A database created from
// that file rejected the whole proposal and SRS-request workflow.
func TestMigrationAcceptsApprovedAndRejectedStatuses(t *testing.T) {
	conn := openMigrated(t)
	seedParents(t, conn)

	mustExec(t, conn, `INSERT INTO proposed_tasks (project_id, ai_title, status, created_at)
		VALUES (1, 'tarea aprobada', 'approved', ?)`, ts)
	mustExec(t, conn, `INSERT INTO proposed_tasks (project_id, ai_title, status, created_at)
		VALUES (1, 'tarea rechazada', 'rejected', ?)`, ts)
	mustExec(t, conn, `INSERT INTO srs_requests (project_id, client_id, content, status, created_at)
		VALUES (1, 1, 'cambio', 'approved', ?)`, ts)
	mustExec(t, conn, `INSERT INTO srs_requests (project_id, client_id, content, status, created_at)
		VALUES (1, 1, 'otro', 'rejected', ?)`, ts)
}

func TestCurrencyMustBeMXN(t *testing.T) {
	conn := openMigrated(t)
	seedParents(t, conn)

	if _, err := conn.Exec(`INSERT INTO projects (name, client_id, currency, created_at, updated_at)
		VALUES ('Dolares', 1, 'USD', ?, ?)`, ts, ts); err == nil {
		t.Fatal("a project in USD must be rejected")
	}
	if _, err := conn.Exec(`INSERT INTO projects (name, client_id, created_at, updated_at)
		VALUES ('Sin moneda', 1, ?, ?)`, ts, ts); err == nil {
		t.Fatal("an insert that omits currency must not silently fall back to USD")
	}
	if _, err := conn.Exec(`UPDATE projects SET currency = 'EUR' WHERE id = 1`); err == nil {
		t.Fatal("changing the currency away from MXN must be rejected")
	}
}

func TestMigrationCreatesLookupIndexes(t *testing.T) {
	conn := openMigrated(t)

	want := []string{
		"idx_resources_r2_key",
		"idx_srs_versions_project_version",
		"idx_payment_claims_billing",
		"idx_refresh_tokens_user",
		"idx_password_resets_user",
		"idx_events_project_created",
		"idx_deliverables_project_sprint",
	}
	for _, name := range want {
		var found string
		err := conn.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name = ?`, name).Scan(&found)
		if err != nil {
			t.Fatalf("index %s missing: %v", name, err)
		}
	}
}

// The download path resolved every resource by r2_key with a full scan.
func TestResourceLookupUsesIndex(t *testing.T) {
	conn := openMigrated(t)
	seedParents(t, conn)

	rows, err := conn.Query(`EXPLAIN QUERY PLAN SELECT * FROM resources WHERE r2_key = 'projects/1/x.txt'`)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()

	usedIndex := false
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if strings.Contains(detail, "idx_resources_r2_key") {
			usedIndex = true
		}
		if strings.Contains(detail, "SCAN resources") {
			t.Fatalf("query plan still scans the table: %s", detail)
		}
	}
	if !usedIndex {
		t.Fatal("expected the query plan to use idx_resources_r2_key")
	}
}
