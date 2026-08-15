ALTER TABLE drafts ADD COLUMN html_body text NOT NULL DEFAULT '';
ALTER TABLE outbox ADD COLUMN html_body text NOT NULL DEFAULT '';
