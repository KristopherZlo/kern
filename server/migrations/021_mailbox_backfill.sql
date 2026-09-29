ALTER TABLE provider_sync_states
    ADD COLUMN backfill_page_token text NOT NULL DEFAULT '',
    ADD COLUMN history_complete boolean NOT NULL DEFAULT false;
