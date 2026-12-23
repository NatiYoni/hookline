package integration

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/NatiYoni/hookline/internal/store"
)

// TestOpenInSchemaKeepsTablesOutOfPublic checks that HOOKLINE_DB_SCHEMA puts
// every Hookline table in its own schema, so a shared database's other
// tables are never touched.
func TestOpenInSchemaKeepsTablesOutOfPublic(t *testing.T) {
	ctx := context.Background()
	url := os.Getenv("HOOKLINE_TEST_DATABASE_URL")
	if _, err := testStore.Pool().Exec(ctx, `DROP SCHEMA IF EXISTS hl_schema_test CASCADE`); err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenInSchema(ctx, url, "hl_schema_test")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CreateTenant(ctx, "schema-test"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := testStore.Pool().QueryRow(ctx,
		`SELECT count(*) FROM hl_schema_test.tenants WHERE name = 'schema-test'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("tenant not in hl_schema_test: %d rows", n)
	}
	if err := testStore.Pool().QueryRow(ctx,
		`SELECT count(*) FROM public.tenants WHERE name = 'schema-test'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("tenant leaked into public: %d rows", n)
	}

	if _, err := store.OpenInSchema(ctx, url, "bad; DROP TABLE x"); err == nil || !strings.Contains(err.Error(), "invalid schema") {
		t.Fatalf("bad schema name: got %v", err)
	}
	if _, err := testStore.Pool().Exec(ctx, `DROP SCHEMA hl_schema_test CASCADE`); err != nil {
		t.Fatal(err)
	}
}
