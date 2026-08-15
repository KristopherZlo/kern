ALTER TABLE threads
    DROP CONSTRAINT threads_mail_account_id_provider_thread_id_key;

CREATE UNIQUE INDEX threads_provider_id_idx
    ON threads (mail_account_id, provider_thread_id)
    WHERE provider_thread_id IS NOT NULL;
