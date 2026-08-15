ALTER TABLE mail_accounts
    ADD COLUMN signature_text text NOT NULL DEFAULT '',
    ADD COLUMN signature_html text NOT NULL DEFAULT '';
