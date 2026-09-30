package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestEmbeddedMigrationsAreOrderedAndTransactionSafe(t *testing.T) {
	files, err := migrationFiles()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"001_initial.sql", "002_runtime_store.sql", "003_allow_local_threads.sql", "004_session_csrf.sql", "005_google_oauth.sql", "006_sync_fields.sql", "007_sync_classification.sql", "008_folder_rule_matching.sql", "009_outbox_delivery.sql", "010_close_legacy_outbox.sql", "011_outbox_copies.sql", "012_rich_outgoing.sql", "013_attachment_uploads.sql", "014_inline_attachment_uploads.sql", "015_default_sender_invariant.sql", "016_account_signatures.sql", "017_folder_pins.sql", "018_push_subscriptions.sql", "019_standalone_draft.sql", "020_outbox_conversation_origin.sql", "021_mailbox_backfill.sql", "022_mixed_spam_conversations.sql", "023_refresh_email_layout.sql", "024_remove_hidden_email_filler.sql", "025_list_unsubscribe.sql", "026_contact_avatars.sql", "027_editable_folder_rules.sql", "028_draft_revisions.sql", "029_read_state_jobs.sql", "030_unknown_delivery.sql", "031_full_sync_reconciliation.sql", "032_oauth_provider.sql"}
	if len(files) != len(want) {
		t.Fatalf("migration files are %#v", files)
	}
	for index := range want {
		if files[index] != want[index] {
			t.Fatalf("migration files are %#v", files)
		}
		content, err := migrationFS.ReadFile("migrations/" + files[index])
		if err != nil {
			t.Fatal(err)
		}
		normalized := strings.ToUpper(strings.TrimSpace(string(content)))
		if strings.HasPrefix(normalized, "BEGIN") || strings.HasSuffix(normalized, "COMMIT;") {
			t.Fatalf("migration %q manages its own transaction", files[index])
		}
	}
}

func TestRunMigrationsWithPostgres(t *testing.T) {
	databaseURL := os.Getenv("KERN_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KERN_TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := RunMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := RunMigrations(ctx, pool); err != nil {
		t.Fatalf("second migration run failed: %v", err)
	}
	files, err := migrationFiles()
	if err != nil {
		t.Fatal(err)
	}
	var migrationCount int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM schema_migrations").Scan(&migrationCount); err != nil {
		t.Fatal(err)
	}
	if migrationCount != len(files) {
		t.Fatalf("got %d applied migrations, want %d", migrationCount, len(files))
	}
	var hasOutbox bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass('public.outbox') IS NOT NULL").Scan(&hasOutbox); err != nil {
		t.Fatal(err)
	}
	if !hasOutbox {
		t.Fatal("outbox table was not created")
	}
}

func TestLayoutMigrationRestartsImport(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := context.Background()
	if _, err := fixture.store.pool.Exec(ctx, `INSERT INTO provider_sync_states (
		mail_account_id, cursor, backfill_page_token, history_complete
	) VALUES ($1, 'current-history', 'old-page', true)`, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	migration, err := migrationFS.ReadFile("migrations/023_refresh_email_layout.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	var cursor, page string
	var complete bool
	if err := fixture.store.pool.QueryRow(ctx, `SELECT cursor, backfill_page_token, history_complete
		FROM provider_sync_states WHERE mail_account_id = $1`, fixture.accountID).Scan(&cursor, &page, &complete); err != nil {
		t.Fatal(err)
	}
	if cursor != "current-history" || page != "" || complete {
		t.Fatalf("import state is cursor %q, page %q, complete %t", cursor, page, complete)
	}
}

func TestHiddenFillerMigrationRestartsImport(t *testing.T) {
	fixture := newPostgresFixture(t)
	ctx := context.Background()
	if _, err := fixture.store.pool.Exec(ctx, `INSERT INTO provider_sync_states (
		mail_account_id, cursor, backfill_page_token, history_complete
	) VALUES ($1, 'current-history', 'old-page', true)`, fixture.accountID); err != nil {
		t.Fatal(err)
	}
	migration, err := migrationFS.ReadFile("migrations/024_remove_hidden_email_filler.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.pool.Exec(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	var cursor, page string
	var complete bool
	if err := fixture.store.pool.QueryRow(ctx, `SELECT cursor, backfill_page_token, history_complete
		FROM provider_sync_states WHERE mail_account_id = $1`, fixture.accountID).Scan(&cursor, &page, &complete); err != nil {
		t.Fatal(err)
	}
	if cursor != "current-history" || page != "" || complete {
		t.Fatalf("import state is cursor %q, page %q, complete %t", cursor, page, complete)
	}
}
