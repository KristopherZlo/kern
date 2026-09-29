ALTER TABLE mail_accounts ADD COLUMN avatar_url text NOT NULL DEFAULT '';
ALTER TABLE contacts ADD COLUMN avatar_url text NOT NULL DEFAULT '';
ALTER TABLE provider_sync_states ADD COLUMN contact_photos_synced_at timestamptz;
