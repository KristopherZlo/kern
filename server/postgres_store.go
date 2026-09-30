package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresStore struct {
	pool        *pgxpool.Pool
	mu          sync.RWMutex
	subscribers map[chan Event]string
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool, subscribers: make(map[chan Event]string)}
}

func (s *PostgresStore) EnsureUser(ctx context.Context, userID, email string) error {
	return ensurePostgresUser(ctx, s.pool, userID, email)
}

func ensurePostgresUser(ctx context.Context, pool *pgxpool.Pool, userID, email string) error {
	transaction, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start user setup: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	if _, err := transaction.Exec(ctx, `INSERT INTO users (id, email) VALUES ($1, $2)
		ON CONFLICT (id) DO NOTHING`, userID, email); err != nil {
		return fmt.Errorf("create user: %w", err)
	}
	defaults := []Folder{
		{ID: "all", Name: "All mail", Icon: "inbox", Order: 0, System: true},
		{ID: "unread", Name: "Unread", Icon: "mail", Order: 1, System: true},
		{ID: "important", Name: "Important", Icon: "star", Order: 2, System: true},
		{ID: "people", Name: "People", Icon: "person", Order: 3, System: true},
		{ID: "work", Name: "Work", Icon: "briefcase", Order: 4, System: true},
		{ID: "school", Name: "School", Icon: "school", Order: 5, System: true},
		{ID: "services", Name: "Services", Icon: "service", Order: 6, System: true},
		{ID: "newsletters", Name: "Newsletters", Icon: "newsletter", Order: 7, System: true},
		{ID: "receipts", Name: "Receipts", Icon: "receipt", Order: 8, System: true},
		{ID: "archive", Name: "Archive", Icon: "archive", Order: 9, System: true},
		{ID: "spam", Name: "Spam", Icon: "shield", Order: 10, System: true},
	}
	for _, folder := range defaults {
		var databaseID string
		err := transaction.QueryRow(ctx, `INSERT INTO folders (user_id, name, icon, position, is_system, slug)
			VALUES ($1, $2, $3, $4, true, $5)
			ON CONFLICT (user_id, name) DO NOTHING RETURNING id::text`,
			userID, folder.Name, folder.Icon, folder.Order, folder.ID).Scan(&databaseID)
		inserted := err == nil
		if errors.Is(err, pgx.ErrNoRows) {
			err = transaction.QueryRow(ctx, `UPDATE folders SET slug = $3, is_system = true
				WHERE user_id = $1 AND name = $2 RETURNING id::text`, userID, folder.Name, folder.ID).Scan(&databaseID)
		}
		if err != nil {
			return fmt.Errorf("create system folder %s: %w", folder.ID, err)
		}
		if inserted {
			for _, rule := range defaultFolderRules(folder.ID) {
				if _, err := transaction.Exec(ctx, `INSERT INTO folder_rules (folder_id, field, value, exclude)
					VALUES ($1, $2, $3, $4)`, databaseID, rule.Field, rule.Value, rule.Exclude); err != nil {
					return fmt.Errorf("create system folder rule %s: %w", folder.ID, err)
				}
			}
		}
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit user setup: %w", err)
	}
	return nil
}

func (s *PostgresStore) Accounts(ctx context.Context, userID string) ([]Account, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.id::text, COALESCE(NULLIF(a.display_name, ''), a.address), a.address, a.provider,
		a.is_default_sender, a.signature_text, a.signature_html, s.last_success_at, COALESCE(s.last_error_code, ''), COALESCE(s.history_complete, false), a.avatar_url
		FROM mail_accounts a LEFT JOIN provider_sync_states s ON s.mail_account_id = a.id
		WHERE a.user_id = $1 ORDER BY a.is_default_sender DESC, a.created_at`, userID)
	if err != nil {
		return nil, fmt.Errorf("list accounts: %w", err)
	}
	defer rows.Close()
	accounts := make([]Account, 0)
	for rows.Next() {
		var account Account
		if err := rows.Scan(&account.ID, &account.Name, &account.Address, &account.Provider, &account.DefaultSender, &account.Signature, &account.SignatureHTML,
			&account.LastSyncAt, &account.SyncError, &account.HistoryComplete, &account.AvatarURL); err != nil {
			return nil, fmt.Errorf("scan account: %w", err)
		}
		accounts = append(accounts, account)
	}
	return accounts, rows.Err()
}

func (s *PostgresStore) SetDefaultAccount(ctx context.Context, userID, accountID string) (Account, error) {
	transaction, err := s.pool.Begin(ctx)
	if err != nil {
		return Account{}, fmt.Errorf("start default account update: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var account Account
	if _, err := transaction.Exec(ctx, `UPDATE mail_accounts SET is_default_sender = false WHERE user_id = $1`, userID); err != nil {
		return Account{}, fmt.Errorf("clear default account: %w", err)
	}
	err = transaction.QueryRow(ctx, `UPDATE mail_accounts SET is_default_sender = true
		WHERE user_id = $1 AND id::text = $2
		RETURNING id::text, COALESCE(NULLIF(display_name, ''), address), address, provider, signature_text, signature_html, avatar_url`, userID, accountID).Scan(
		&account.ID, &account.Name, &account.Address, &account.Provider, &account.Signature, &account.SignatureHTML, &account.AvatarURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, errNotFound
	}
	if err != nil {
		return Account{}, fmt.Errorf("update default account: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return Account{}, fmt.Errorf("commit default account update: %w", err)
	}
	account.DefaultSender = true
	s.publish(userID, Event{Type: "account.updated", ID: accountID})
	return account, nil
}

func (s *PostgresStore) SetAccountSignature(ctx context.Context, userID, accountID, signature, signatureHTML string) (Account, error) {
	signature, signatureHTML, err := normalizeAccountSignature(signature, signatureHTML)
	if err != nil {
		return Account{}, err
	}
	var account Account
	err = s.pool.QueryRow(ctx, `UPDATE mail_accounts SET signature_text = $3, signature_html = $4
		WHERE user_id = $1 AND id::text = $2
		RETURNING id::text, COALESCE(NULLIF(display_name, ''), address), address, provider, is_default_sender,
			signature_text, signature_html, avatar_url`, userID, accountID, signature, signatureHTML).Scan(
		&account.ID, &account.Name, &account.Address, &account.Provider, &account.DefaultSender, &account.Signature, &account.SignatureHTML, &account.AvatarURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, errNotFound
	}
	if err != nil {
		return Account{}, fmt.Errorf("update account signature: %w", err)
	}
	s.publish(userID, Event{Type: "account.updated", ID: accountID})
	return account, nil
}

func (s *PostgresStore) DeleteAccount(ctx context.Context, userID, accountID string) error {
	transaction, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start account deletion: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var wasDefault bool
	if err := transaction.QueryRow(ctx, `SELECT is_default_sender FROM mail_accounts
		WHERE user_id = $1 AND id::text = $2 FOR UPDATE`, userID, accountID).Scan(&wasDefault); errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	} else if err != nil {
		return fmt.Errorf("load account for deletion: %w", err)
	}
	var accountCount int
	if err := transaction.QueryRow(ctx, `SELECT count(*) FROM mail_accounts WHERE user_id = $1`, userID).Scan(&accountCount); err != nil {
		return fmt.Errorf("count email accounts: %w", err)
	}
	if accountCount <= 1 {
		return errLastAccount
	}
	if _, err := transaction.Exec(ctx, `UPDATE conversations c SET primary_mail_account_id = (
		SELECT t.mail_account_id FROM threads t WHERE t.conversation_id = c.id AND t.mail_account_id::text <> $2
		ORDER BY t.created_at, t.id LIMIT 1
	) WHERE c.user_id = $1 AND c.primary_mail_account_id::text = $2`, userID, accountID); err != nil {
		return fmt.Errorf("reassign account conversations: %w", err)
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM mail_accounts WHERE user_id = $1 AND id::text = $2`, userID, accountID); err != nil {
		return fmt.Errorf("delete email account: %w", err)
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM conversations c WHERE c.user_id = $1
		AND NOT EXISTS (SELECT 1 FROM threads t WHERE t.conversation_id = c.id)`, userID); err != nil {
		return fmt.Errorf("delete empty conversations: %w", err)
	}
	if wasDefault {
		if _, err := transaction.Exec(ctx, `UPDATE mail_accounts SET is_default_sender = true WHERE id = (
			SELECT id FROM mail_accounts WHERE user_id = $1 ORDER BY created_at, id LIMIT 1
		)`, userID); err != nil {
			return fmt.Errorf("select replacement default account: %w", err)
		}
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit account deletion: %w", err)
	}
	s.publish(userID, Event{Type: "account.deleted", ID: accountID})
	return nil
}

func (s *PostgresStore) Folders(ctx context.Context, userID, accountID string) ([]Folder, error) {
	rows, err := s.pool.Query(ctx, `SELECT f.id::text, COALESCE(f.slug, f.id::text), f.name, f.icon, f.position, f.is_system,
		(SELECT count(*) FROM messages m
			JOIN threads t ON t.id = m.thread_id
			JOIN conversations c ON c.id = t.conversation_id
			WHERE c.user_id = $1 AND m.sender_kind = 'them' AND m.read_state <> 'read' AND m.deleted_at IS NULL
			AND NOT COALESCE('TRASH' = ANY(m.provider_labels), false)
			AND ($2 = '' OR $2 = 'all' OR t.mail_account_id::text = $2)
			AND CASE
				WHEN f.slug = 'spam' THEN COALESCE('SPAM' = ANY(m.provider_labels), false)
				WHEN f.slug = 'archive' THEN c.archived AND NOT c.spam AND NOT COALESCE('SPAM' = ANY(m.provider_labels), false)
				WHEN f.slug IN ('all', 'unread') THEN NOT c.archived AND NOT c.spam AND NOT COALESCE('SPAM' = ANY(m.provider_labels), false)
				ELSE NOT c.archived AND NOT c.spam AND NOT COALESCE('SPAM' = ANY(m.provider_labels), false) AND (
					EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id
						AND fc.conversation_id = c.id AND fc.assignment = 'include' AND fc.source = 'manual')
					OR (NOT EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id
						AND fc.conversation_id = c.id AND fc.assignment = 'exclude' AND fc.source = 'manual') AND (
						EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id
							AND fc.conversation_id = c.id AND fc.assignment = 'include' AND fc.source = 'automatic')
						OR (EXISTS (SELECT 1 FROM folder_rules r WHERE r.folder_id = f.id AND NOT r.exclude
							AND folder_rule_matches(c.id, r.field, r.value))
							AND NOT EXISTS (SELECT 1 FROM folder_rules r WHERE r.folder_id = f.id AND r.exclude
								AND folder_rule_matches(c.id, r.field, r.value))))))
			END) AS unread_count
		FROM folders f WHERE f.user_id = $1 ORDER BY f.position`, userID, strings.TrimSpace(accountID))
	if err != nil {
		return nil, fmt.Errorf("list folders: %w", err)
	}
	defer rows.Close()
	folders := make([]Folder, 0)
	indexes := make(map[string]int)
	for rows.Next() {
		var databaseID string
		var folder Folder
		if err := rows.Scan(&databaseID, &folder.ID, &folder.Name, &folder.Icon, &folder.Order, &folder.System, &folder.UnreadCount); err != nil {
			return nil, fmt.Errorf("scan folder: %w", err)
		}
		indexes[databaseID] = len(folders)
		folders = append(folders, folder)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list folders: %w", err)
	}
	ruleRows, err := s.pool.Query(ctx, `SELECT r.folder_id::text, r.field, r.value, r.exclude
		FROM folder_rules r JOIN folders f ON f.id = r.folder_id WHERE f.user_id = $1 ORDER BY r.id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list folder rules: %w", err)
	}
	defer ruleRows.Close()
	for ruleRows.Next() {
		var folderID string
		var rule FolderRule
		if err := ruleRows.Scan(&folderID, &rule.Field, &rule.Value, &rule.Exclude); err != nil {
			return nil, fmt.Errorf("scan folder rule: %w", err)
		}
		if index, ok := indexes[folderID]; ok {
			folders[index].Rules = append(folders[index].Rules, rule)
		}
	}
	return folders, ruleRows.Err()
}

func (s *PostgresStore) CreateFolder(ctx context.Context, userID, name, icon string, rules []FolderRule) (Folder, error) {
	name = strings.TrimSpace(name)
	icon = strings.TrimSpace(icon)
	if name == "" || len(name) > 60 || icon == "" {
		return Folder{}, errInvalid
	}
	for _, rule := range rules {
		if !validFolderRule(rule) {
			return Folder{}, errInvalid
		}
	}
	transaction, err := s.pool.Begin(ctx)
	if err != nil {
		return Folder{}, fmt.Errorf("start folder creation: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var duplicate bool
	if err := transaction.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM folders WHERE user_id = $1 AND lower(name) = lower($2)
	)`, userID, name).Scan(&duplicate); err != nil {
		return Folder{}, fmt.Errorf("check folder name: %w", err)
	}
	if duplicate {
		return Folder{}, fmt.Errorf("%w: folder name already exists", errInvalid)
	}
	var folder Folder
	if err := transaction.QueryRow(ctx, `INSERT INTO folders (user_id, name, icon, position)
		VALUES ($1, $2, $3, (SELECT COALESCE(max(position), -1) + 1 FROM folders WHERE user_id = $1))
		RETURNING id::text, name, icon, position, is_system`, userID, name, icon).
		Scan(&folder.ID, &folder.Name, &folder.Icon, &folder.Order, &folder.System); err != nil {
		var postgresError *pgconn.PgError
		if errors.As(err, &postgresError) && postgresError.Code == "23505" {
			return Folder{}, fmt.Errorf("%w: folder already exists", errInvalid)
		}
		return Folder{}, fmt.Errorf("create folder: %w", err)
	}
	for _, rule := range rules {
		if _, err := transaction.Exec(ctx, `INSERT INTO folder_rules (folder_id, field, value, exclude)
			VALUES ($1, $2, $3, $4)`, folder.ID, rule.Field, strings.TrimSpace(rule.Value), rule.Exclude); err != nil {
			return Folder{}, fmt.Errorf("create folder rule: %w", err)
		}
	}
	if err := transaction.Commit(ctx); err != nil {
		return Folder{}, fmt.Errorf("commit folder creation: %w", err)
	}
	folder.Rules = append([]FolderRule(nil), rules...)
	s.publish(userID, Event{Type: "folder.created", ID: folder.ID})
	return folder, nil
}

func (s *PostgresStore) UpdateFolder(ctx context.Context, userID, folderID, name, icon string, rules []FolderRule) (Folder, error) {
	name = strings.TrimSpace(name)
	icon = strings.TrimSpace(icon)
	if name == "" || len(name) > 60 || icon == "" {
		return Folder{}, errInvalid
	}
	for _, rule := range rules {
		if !validFolderRule(rule) {
			return Folder{}, errInvalid
		}
	}
	transaction, err := s.pool.Begin(ctx)
	if err != nil {
		return Folder{}, fmt.Errorf("start folder update: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var databaseID, slug string
	var folder Folder
	err = transaction.QueryRow(ctx, `SELECT id::text, COALESCE(slug, ''), COALESCE(slug, id::text), name, icon, position, is_system
		FROM folders WHERE user_id = $1 AND COALESCE(slug, id::text) = $2 FOR UPDATE`, userID, folderID).Scan(
		&databaseID, &slug, &folder.ID, &folder.Name, &folder.Icon, &folder.Order, &folder.System)
	if errors.Is(err, pgx.ErrNoRows) {
		return Folder{}, errNotFound
	}
	if err != nil {
		return Folder{}, fmt.Errorf("load folder for update: %w", err)
	}
	if contains([]string{"all", "unread", "archive", "spam"}, slug) {
		return Folder{}, errInvalid
	}
	if !folder.System {
		if _, err := transaction.Exec(ctx, `UPDATE folders SET name = $3, icon = $4 WHERE user_id = $1 AND id = $2`, userID, databaseID, name, icon); err != nil {
			var postgresError *pgconn.PgError
			if errors.As(err, &postgresError) && postgresError.Code == "23505" {
				return Folder{}, fmt.Errorf("%w: folder name already exists", errInvalid)
			}
			return Folder{}, fmt.Errorf("update folder: %w", err)
		}
		folder.Name, folder.Icon = name, icon
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM folder_rules WHERE folder_id = $1`, databaseID); err != nil {
		return Folder{}, fmt.Errorf("replace folder rules: %w", err)
	}
	for _, rule := range rules {
		if _, err := transaction.Exec(ctx, `INSERT INTO folder_rules (folder_id, field, value, exclude) VALUES ($1, $2, $3, $4)`,
			databaseID, rule.Field, strings.TrimSpace(rule.Value), rule.Exclude); err != nil {
			return Folder{}, fmt.Errorf("save folder rule: %w", err)
		}
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM folder_conversations WHERE folder_id = $1 AND source = 'automatic'`, databaseID); err != nil {
		return Folder{}, fmt.Errorf("clear old folder classification: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return Folder{}, fmt.Errorf("commit folder update: %w", err)
	}
	folder.Rules = append([]FolderRule(nil), rules...)
	s.publish(userID, Event{Type: "folder.updated", ID: folder.ID})
	return folder, nil
}

const conversationColumns = `c.id::text, c.display_name, c.display_address, c.initials, c.color, c.preview,
	c.updated_at, c.pinned, c.muted, c.archived, c.spam, COALESCE(c.primary_mail_account_id::text, ''),
	ARRAY(SELECT COALESCE(f.slug, f.id::text) FROM pinned_conversations pc JOIN folders f ON f.id = pc.folder_id
		WHERE pc.conversation_id = c.id ORDER BY f.position),
	COALESCE(d.text_body, ''), COALESCE(d.html_body, ''),
	COALESCE((SELECT jsonb_agg(jsonb_build_object('id', u.id::text, 'name', u.file_name, 'size', u.byte_size, 'type', u.content_type,
		'inline', u.is_inline, 'contentId', CASE WHEN u.is_inline THEN 'kern-' || u.id::text ELSE '' END)
		ORDER BY array_position(d.attachment_upload_ids, u.id)) FROM attachment_uploads u
		WHERE u.id = ANY(d.attachment_upload_ids)), '[]'::jsonb),
	COALESCE(d.mail_account_id::text, ''), COALESCE(d.recipient_addresses, '{}'::text[]),
	COALESCE(d.cc_addresses, '{}'::text[]), COALESCE(d.bcc_addresses, '{}'::text[]),
	COALESCE(d.subject, ''), COALESCE(d.thread_id::text, ''), COALESCE(d.revision::text, ''),
	ARRAY(SELECT COALESCE(f.slug, f.id::text) FROM folders f WHERE f.user_id = c.user_id
		AND COALESCE(f.slug, '') NOT IN ('all', 'unread', 'archive', 'spam') AND (
			EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id AND fc.conversation_id = c.id
				AND fc.assignment = 'include' AND fc.source = 'manual')
			OR (NOT EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id AND fc.conversation_id = c.id
				AND fc.assignment = 'exclude' AND fc.source = 'manual') AND (
				EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id AND fc.conversation_id = c.id
					AND fc.assignment = 'include' AND fc.source = 'automatic')
				OR (EXISTS (SELECT 1 FROM folder_rules r WHERE r.folder_id = f.id AND NOT r.exclude
					AND folder_rule_matches(c.id, r.field, r.value))
					AND NOT EXISTS (SELECT 1 FROM folder_rules r WHERE r.folder_id = f.id AND r.exclude
						AND folder_rule_matches(c.id, r.field, r.value)))
			))) ORDER BY f.position),
	(SELECT count(*) FROM messages m JOIN threads t ON t.id = m.thread_id
		WHERE t.conversation_id = c.id AND m.sender_kind = 'them' AND m.read_state <> 'read' AND m.deleted_at IS NULL),
	COALESCE((SELECT contact.avatar_url FROM contacts contact JOIN contact_identities identity ON identity.contact_id = contact.id
		WHERE contact.user_id = c.user_id AND lower(identity.address) = lower(c.display_address) AND contact.avatar_url <> '' LIMIT 1), '')`

// Folder membership belongs to messages; a sender can have both normal mail and spam.
func scopedConversationColumns(folderParameter string) string {
	scope := `NOT ('TRASH' = ANY(m.provider_labels)) AND (` + folderParameter + ` = 'everything' OR ('SPAM' = ANY(m.provider_labels)) = (` + folderParameter + ` = 'spam'))`
	columns := strings.Replace(conversationColumns, "c.preview", `COALESCE((SELECT left(m.text_body, 500) FROM messages m
		JOIN threads t ON t.id = m.thread_id WHERE t.conversation_id = c.id AND m.deleted_at IS NULL AND `+scope+`
		ORDER BY m.sent_at DESC, m.id DESC LIMIT 1), '')`, 1)
	return strings.Replace(columns, "m.read_state <> 'read' AND m.deleted_at IS NULL)", "m.read_state <> 'read' AND m.deleted_at IS NULL AND "+scope+")", 1)
}

func scanConversation(row pgx.Row) (Conversation, error) {
	var conversation Conversation
	var draftAttachments []byte
	if err := row.Scan(
		&conversation.ID, &conversation.Name, &conversation.Address, &conversation.Initials, &conversation.Color,
		&conversation.Preview, &conversation.Updated, &conversation.Pinned, &conversation.Muted, &conversation.Archived,
		&conversation.Spam, &conversation.Account, &conversation.PinnedFolders, &conversation.Draft, &conversation.DraftHTML, &draftAttachments,
		&conversation.DraftAccount, &conversation.DraftRecipients, &conversation.DraftCC, &conversation.DraftBCC, &conversation.DraftSubject, &conversation.DraftThread, &conversation.DraftRevision,
		&conversation.Folders, &conversation.Unread, &conversation.AvatarURL,
	); err != nil {
		return Conversation{}, err
	}
	if err := json.Unmarshal(draftAttachments, &conversation.DraftAttachments); err != nil {
		return Conversation{}, fmt.Errorf("decode draft attachments: %w", err)
	}
	return conversation, nil
}

func (s *PostgresStore) Conversations(ctx context.Context, userID, folderID, accountID, query string, options ...PageRequest) ([]Conversation, error) {
	page := pageOptions(options)
	folderID = strings.TrimSpace(folderID)
	accountID = strings.TrimSpace(accountID)
	query = strings.TrimSpace(query)
	pinExpression := `EXISTS (SELECT 1 FROM pinned_conversations pc JOIN folders pf ON pf.id = pc.folder_id
		WHERE pc.conversation_id = c.id AND COALESCE(pf.slug, pf.id::text) = CASE WHEN $2 IN ('', 'everything') THEN 'all' ELSE $2 END)`
	cursorClause := `($7 = '' OR (` + pinExpression + `, c.updated_at, c.id::text) < ($5::boolean, $6::timestamptz, $7::text))`
	orderClause := pinExpression + ` DESC, c.updated_at DESC, c.id::text DESC`
	limitParameter := "$8"
	arguments := []any{userID, folderID, accountID, query, page.Before.Pinned, page.Before.At, page.Before.ID, page.Limit + 1}
	if page.Order != "pinned" {
		comparison := "<"
		direction := "DESC"
		if page.Order == "oldest" {
			comparison = ">"
			direction = "ASC"
		}
		cursorClause = `($6 = '' OR (c.updated_at, c.id::text) ` + comparison + ` ($5::timestamptz, $6::text))`
		orderClause = `c.updated_at ` + direction + `, c.id::text ` + direction
		limitParameter = "$7"
		arguments = []any{userID, folderID, accountID, query, page.Before.At, page.Before.ID, page.Limit + 1}
	}
	rows, err := s.pool.Query(ctx, `SELECT `+scopedConversationColumns("$2")+`
		FROM conversations c
		LEFT JOIN drafts d ON d.user_id = c.user_id AND d.conversation_id = c.id
		WHERE c.user_id = $1
		AND (NOT EXISTS (SELECT 1 FROM messages vm JOIN threads vt ON vt.id = vm.thread_id
			WHERE vt.conversation_id = c.id AND vm.deleted_at IS NULL)
			OR EXISTS (SELECT 1 FROM messages vm JOIN threads vt ON vt.id = vm.thread_id
				WHERE vt.conversation_id = c.id AND vm.deleted_at IS NULL AND NOT ('TRASH' = ANY(vm.provider_labels))
				AND ($2 = 'everything' OR ('SPAM' = ANY(vm.provider_labels)) = ($2 = 'spam'))))
		AND `+cursorClause+`
		AND ($3 = '' OR $3 = 'all' OR EXISTS (
			SELECT 1 FROM threads at WHERE at.conversation_id = c.id AND at.mail_account_id::text = $3
		))
		AND (
			$2 = 'everything'
			OR ($2 IN ('', 'all') AND NOT c.archived AND NOT c.spam)
			OR ($2 = 'archive' AND c.archived AND NOT c.spam)
			OR ($2 = 'spam' AND EXISTS (SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
				WHERE t.conversation_id = c.id AND m.deleted_at IS NULL AND 'SPAM' = ANY(m.provider_labels)))
			OR ($2 = 'unread' AND NOT c.archived AND NOT c.spam AND EXISTS (
				SELECT 1 FROM messages um JOIN threads ut ON ut.id = um.thread_id
				WHERE ut.conversation_id = c.id AND um.sender_kind = 'them' AND um.read_state <> 'read' AND um.deleted_at IS NULL
			))
			OR ($2 NOT IN ('', 'all', 'everything', 'archive', 'spam', 'unread') AND NOT c.archived AND NOT c.spam AND EXISTS (
				SELECT 1 FROM folders f WHERE f.user_id = $1 AND COALESCE(f.slug, f.id::text) = $2 AND (
					EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id
						AND fc.conversation_id = c.id AND fc.assignment = 'include' AND fc.source = 'manual')
					OR (NOT EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id
						AND fc.conversation_id = c.id AND fc.assignment = 'exclude' AND fc.source = 'manual')
						AND (EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id
							AND fc.conversation_id = c.id AND fc.assignment = 'include' AND fc.source = 'automatic')
							OR (EXISTS (SELECT 1 FROM folder_rules r WHERE r.folder_id = f.id AND NOT r.exclude
								AND folder_rule_matches(c.id, r.field, r.value))
								AND NOT EXISTS (SELECT 1 FROM folder_rules r WHERE r.folder_id = f.id AND r.exclude
									AND folder_rule_matches(c.id, r.field, r.value))))
					)
				)
			))
		)
		AND ($4 = '' OR lower(c.display_name || ' ' || c.display_address || ' ' || c.preview) LIKE '%' || lower($4) || '%'
			OR EXISTS (SELECT 1 FROM messages sm JOIN threads st ON st.id = sm.thread_id
				WHERE st.conversation_id = c.id AND sm.deleted_at IS NULL AND NOT ('TRASH' = ANY(sm.provider_labels))
				AND sm.search_document @@ plainto_tsquery('simple', $4))
			OR EXISTS (SELECT 1 FROM attachments sa JOIN messages sm ON sm.id = sa.message_id JOIN threads st ON st.id = sm.thread_id
				WHERE st.conversation_id = c.id AND sm.deleted_at IS NULL AND NOT ('TRASH' = ANY(sm.provider_labels))
				AND lower(sa.file_name) LIKE '%' || lower($4) || '%'))
		ORDER BY `+orderClause+` LIMIT `+limitParameter, arguments...)
	if err != nil {
		return nil, fmt.Errorf("list conversations: %w", err)
	}
	defer rows.Close()
	conversations := make([]Conversation, 0)
	for rows.Next() {
		conversation, err := scanConversation(rows)
		if err != nil {
			return nil, fmt.Errorf("scan conversation: %w", err)
		}
		pinFolder := folderID
		if pinFolder == "" || pinFolder == "everything" {
			pinFolder = "all"
		}
		conversation.Pinned = contains(conversation.PinnedFolders, pinFolder)
		if folderID == "spam" {
			conversation.Spam = true
		}
		conversations = append(conversations, conversation)
	}
	return conversations, rows.Err()
}

func (s *PostgresStore) Conversation(ctx context.Context, userID, id string, options ...PageRequest) (Conversation, error) {
	page := pageOptions(options)
	conversation, err := scanConversation(s.pool.QueryRow(ctx, `SELECT `+scopedConversationColumns("$3")+`
		FROM conversations c
		LEFT JOIN drafts d ON d.user_id = c.user_id AND d.conversation_id = c.id
		WHERE c.user_id = $1 AND c.id::text = $2`, userID, id, page.Folder))
	if errors.Is(err, pgx.ErrNoRows) {
		return Conversation{}, errNotFound
	}
	if err != nil {
		return Conversation{}, fmt.Errorf("get conversation: %w", err)
	}
	if page.Folder == "spam" {
		conversation.Spam = true
	}
	rows, err := s.pool.Query(ctx, `SELECT m.id::text, COALESCE(m.provider_message_id, ''), COALESCE(t.provider_thread_id, ''),
		t.id::text, m.sender_kind, m.author_name, m.sender_address, m.recipient_addresses, m.cc_addresses, m.bcc_addresses,
		m.subject, m.sent_at, m.text_body, COALESCE(m.sanitized_html, ''), m.read_state,
		COALESCE(m.delivery_state, ''), m.unsubscribe_url, m.one_click_unsubscribe,
		COALESCE((SELECT contact.avatar_url FROM contacts contact JOIN contact_identities identity ON identity.contact_id = contact.id
			WHERE contact.user_id = c.user_id AND lower(identity.address) = lower(m.sender_address) AND contact.avatar_url <> '' LIMIT 1), '')
		FROM messages m JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
		WHERE t.conversation_id = $1 AND m.deleted_at IS NULL AND NOT ('TRASH' = ANY(m.provider_labels))
		AND ($5 = 'everything' OR ('SPAM' = ANY(m.provider_labels)) = ($5 = 'spam'))
		AND ($3 = '' OR (m.sent_at, m.id::text) < ($2::timestamptz, $3::text))
		ORDER BY m.sent_at DESC, m.id::text DESC LIMIT $4`, conversation.ID, page.Before.At, page.Before.ID, page.Limit+1, page.Folder)
	if err != nil {
		return Conversation{}, fmt.Errorf("list messages: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var message Message
		var body string
		if err := rows.Scan(&message.ID, &message.ProviderID, &message.ProviderThreadID, &message.ThreadID, &message.Sender,
			&message.Author, &message.Address, &message.Recipients, &message.CC, &message.BCC,
			&message.Topic, &message.SentAt, &body, &message.HTML, &message.ReadState, &message.Delivery,
			&message.UnsubscribeURL, &message.OneClick, &message.AvatarURL); err != nil {
			return Conversation{}, fmt.Errorf("scan message: %w", err)
		}
		message.Body = strings.Split(body, "\n")
		if message.Sender == "you" {
			message.ReadState = ""
		}
		conversation.Messages = append(conversation.Messages, message)
	}
	if err := rows.Err(); err != nil {
		return Conversation{}, fmt.Errorf("list messages: %w", err)
	}
	if len(conversation.Messages) > page.Limit {
		conversation.Messages = conversation.Messages[:page.Limit]
		last := conversation.Messages[len(conversation.Messages)-1]
		conversation.NextCursor = encodeCursor(PageCursor{ID: last.ID, At: last.SentAt})
	}
	slices.Reverse(conversation.Messages)
	messageIndexes := make(map[string]int)
	messageIDs := make([]string, 0, len(conversation.Messages))
	for index, message := range conversation.Messages {
		messageIndexes[message.ID] = index
		messageIDs = append(messageIDs, message.ID)
	}
	attachmentRows, err := s.pool.Query(ctx, `SELECT a.message_id::text, a.id::text, a.file_name, a.byte_size, a.content_type,
		a.is_inline, COALESCE(a.content_id, '')
		FROM attachments a JOIN messages m ON m.id = a.message_id JOIN threads t ON t.id = m.thread_id
		WHERE t.conversation_id = $1 AND m.id::text = ANY($2::text[]) ORDER BY a.id`, conversation.ID, messageIDs)
	if err != nil {
		return Conversation{}, fmt.Errorf("list attachments: %w", err)
	}
	defer attachmentRows.Close()
	for attachmentRows.Next() {
		var messageID string
		var attachment Attachment
		if err := attachmentRows.Scan(&messageID, &attachment.ID, &attachment.Name, &attachment.Size, &attachment.Type,
			&attachment.Inline, &attachment.ContentID); err != nil {
			return Conversation{}, fmt.Errorf("scan attachment: %w", err)
		}
		if index, ok := messageIndexes[messageID]; ok {
			conversation.Messages[index].Attachments = append(conversation.Messages[index].Attachments, attachment)
		}
	}
	if err := attachmentRows.Err(); err != nil {
		return Conversation{}, fmt.Errorf("list attachments: %w", err)
	}
	return conversation, nil
}

func (s *PostgresStore) PatchConversation(ctx context.Context, userID, id string, patch ConversationPatch) (Conversation, error) {
	transaction, err := s.pool.Begin(ctx)
	if err != nil {
		return Conversation{}, fmt.Errorf("start conversation update: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var exists bool
	if err := transaction.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM conversations WHERE user_id = $1 AND id::text = $2
	)`, userID, id).Scan(&exists); err != nil {
		return Conversation{}, fmt.Errorf("check conversation: %w", err)
	}
	if !exists {
		return Conversation{}, errNotFound
	}
	if _, err := transaction.Exec(ctx, `UPDATE conversations SET
		muted = CASE WHEN $3 THEN $4 ELSE muted END,
		archived = CASE WHEN $5 THEN $6 ELSE archived END,
		spam = CASE WHEN $7 THEN $8 ELSE spam END,
		updated_at = updated_at
		WHERE user_id = $1 AND id::text = $2`,
		userID, id, patch.Muted != nil, boolValue(patch.Muted), patch.Archived != nil, boolValue(patch.Archived),
		patch.Spam != nil, boolValue(patch.Spam)); err != nil {
		return Conversation{}, fmt.Errorf("update conversation: %w", err)
	}
	if patch.Pinned != nil {
		pinFolder := patch.PinFolder
		if pinFolder == "" {
			pinFolder = "all"
		}
		var folderDatabaseID string
		err := transaction.QueryRow(ctx, `SELECT id::text FROM folders
			WHERE user_id = $1 AND COALESCE(slug, id::text) = $2 FOR UPDATE`, userID, pinFolder).Scan(&folderDatabaseID)
		if errors.Is(err, pgx.ErrNoRows) {
			return Conversation{}, errInvalid
		}
		if err != nil {
			return Conversation{}, fmt.Errorf("resolve pin folder: %w", err)
		}
		if *patch.Pinned {
			if _, err := transaction.Exec(ctx, `INSERT INTO pinned_conversations (folder_id, conversation_id, position)
				SELECT $1, $2, COALESCE(max(position), -1) + 1 FROM pinned_conversations WHERE folder_id = $1
				ON CONFLICT (folder_id, conversation_id) DO NOTHING`, folderDatabaseID, id); err != nil {
				return Conversation{}, fmt.Errorf("pin conversation: %w", err)
			}
		} else if _, err := transaction.Exec(ctx, `DELETE FROM pinned_conversations
			WHERE folder_id = $1 AND conversation_id = $2`, folderDatabaseID, id); err != nil {
			return Conversation{}, fmt.Errorf("unpin conversation: %w", err)
		}
		if _, err := transaction.Exec(ctx, `UPDATE conversations SET pinned = EXISTS (
			SELECT 1 FROM pinned_conversations WHERE conversation_id = conversations.id
		) WHERE user_id = $1 AND id::text = $2`, userID, id); err != nil {
			return Conversation{}, fmt.Errorf("refresh conversation pin: %w", err)
		}
	}
	if patch.Spam != nil && *patch.Spam {
		if _, err := transaction.Exec(ctx, `UPDATE conversations SET archived = false WHERE user_id = $1 AND id::text = $2`, userID, id); err != nil {
			return Conversation{}, fmt.Errorf("remove conversation from archive: %w", err)
		}
	}
	if patch.FolderIDs != nil {
		folderDatabaseIDs, err := resolveFolderIDs(ctx, transaction, userID, *patch.FolderIDs)
		if err != nil {
			return Conversation{}, err
		}
		if _, err := transaction.Exec(ctx, `DELETE FROM folder_conversations
			WHERE conversation_id = $1 AND source = 'manual'`, id); err != nil {
			return Conversation{}, fmt.Errorf("clear manual conversation folders: %w", err)
		}
		if _, err := transaction.Exec(ctx, `INSERT INTO folder_conversations (folder_id, conversation_id, assignment, source)
			SELECT f.id, $2, CASE WHEN f.id::text = ANY($3) THEN 'include' ELSE 'exclude' END, 'manual'
			FROM folders f WHERE f.user_id = $1 AND COALESCE(f.slug, '') NOT IN ('all', 'unread', 'archive', 'spam')
			ON CONFLICT (folder_id, conversation_id) DO UPDATE SET assignment = excluded.assignment, source = 'manual'`,
			userID, id, folderDatabaseIDs); err != nil {
			return Conversation{}, fmt.Errorf("assign conversation folders: %w", err)
		}
	}
	if err := transaction.Commit(ctx); err != nil {
		return Conversation{}, fmt.Errorf("commit conversation update: %w", err)
	}
	conversation, err := s.Conversation(ctx, userID, id)
	if err != nil {
		return Conversation{}, err
	}
	s.publish(userID, Event{Type: "conversation.updated", ID: id})
	return conversation, nil
}

func resolveFolderIDs(ctx context.Context, transaction pgx.Tx, userID string, folderIDs []string) ([]string, error) {
	seen := make(map[string]bool, len(folderIDs))
	for _, folderID := range folderIDs {
		if seen[folderID] || folderID == "" || folderID == "all" || folderID == "unread" || folderID == "archive" || folderID == "spam" {
			return nil, errInvalid
		}
		seen[folderID] = true
	}
	if len(folderIDs) == 0 {
		return []string{}, nil
	}
	rows, err := transaction.Query(ctx, `SELECT id::text FROM folders
		WHERE user_id = $1 AND COALESCE(slug, id::text) = ANY($2)`, userID, folderIDs)
	if err != nil {
		return nil, fmt.Errorf("check conversation folders: %w", err)
	}
	defer rows.Close()
	result := make([]string, 0, len(folderIDs))
	for rows.Next() {
		var databaseID string
		if err := rows.Scan(&databaseID); err != nil {
			return nil, fmt.Errorf("scan conversation folder: %w", err)
		}
		result = append(result, databaseID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("check conversation folders: %w", err)
	}
	if len(result) != len(folderIDs) {
		return nil, errInvalid
	}
	return result, nil
}

func boolValue(value *bool) bool {
	return value != nil && *value
}

func (s *PostgresStore) SetReadState(ctx context.Context, userID, messageID, state string) (Message, error) {
	if state != "unread" && state != "read" && state != "keep" {
		return Message{}, errInvalid
	}
	command, err := s.pool.Exec(ctx, `UPDATE messages m SET read_state = $3
		FROM threads t, conversations c
		WHERE m.thread_id = t.id AND t.conversation_id = c.id AND c.user_id = $1
		AND m.id::text = $2 AND m.sender_kind = 'them'`, userID, messageID, state)
	if err != nil {
		return Message{}, fmt.Errorf("update read state: %w", err)
	}
	if command.RowsAffected() == 0 {
		return Message{}, errNotFound
	}
	message, err := s.message(ctx, userID, messageID)
	if err != nil {
		return Message{}, err
	}
	s.publish(userID, Event{Type: "message.read_state_changed", ID: messageID})
	return message, nil
}

func (s *PostgresStore) MessageIDs(ctx context.Context, userID string, selection MessageSelection) ([]string, error) {
	if len(selection.ConversationIDs) > 100 {
		return nil, errInvalid
	}
	if len(selection.ConversationIDs) > 0 {
		seen := make(map[string]bool, len(selection.ConversationIDs))
		for _, id := range selection.ConversationIDs {
			if id == "" || seen[id] {
				return nil, errInvalid
			}
			seen[id] = true
		}
		var owned int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM conversations WHERE user_id = $1 AND id::text = ANY($2::text[])`, userID, selection.ConversationIDs).Scan(&owned); err != nil {
			return nil, fmt.Errorf("check selected conversations: %w", err)
		}
		if owned != len(selection.ConversationIDs) {
			return nil, errNotFound
		}
		rows, err := s.pool.Query(ctx, `SELECT m.id::text FROM messages m
			JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
			WHERE c.user_id = $1 AND c.id::text = ANY($2::text[]) AND m.sender_kind = 'them'
			AND m.deleted_at IS NULL AND NOT ('TRASH' = ANY(m.provider_labels))
			AND (NOT $3 OR m.read_state <> 'read') ORDER BY m.id`, userID, selection.ConversationIDs, selection.UnreadOnly)
		return stringRows(rows, err, "list selected messages")
	}

	folderID := strings.TrimSpace(selection.FolderID)
	if folderID == "" {
		folderID = "all"
	}
	var folderExists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM folders WHERE user_id = $1 AND COALESCE(slug, id::text) = $2)`, userID, folderID).Scan(&folderExists); err != nil {
		return nil, fmt.Errorf("check message folder: %w", err)
	}
	if !folderExists && folderID != "everything" {
		return nil, errNotFound
	}
	rows, err := s.pool.Query(ctx, `SELECT m.id::text FROM messages m
		JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
		WHERE c.user_id = $1 AND m.sender_kind = 'them' AND m.deleted_at IS NULL
		AND NOT ('TRASH' = ANY(m.provider_labels)) AND (NOT $4 OR m.read_state <> 'read')
		AND ($3 = '' OR $3 = 'all' OR m.mail_account_id::text = $3)
		AND (
			$2 = 'everything'
			OR ($2 IN ('all', 'unread') AND NOT c.archived AND NOT c.spam AND NOT ('SPAM' = ANY(m.provider_labels)))
			OR ($2 = 'archive' AND c.archived AND NOT c.spam AND NOT ('SPAM' = ANY(m.provider_labels)))
			OR ($2 = 'spam' AND 'SPAM' = ANY(m.provider_labels))
			OR ($2 NOT IN ('all', 'everything', 'archive', 'spam', 'unread') AND NOT c.archived AND NOT c.spam
				AND NOT ('SPAM' = ANY(m.provider_labels)) AND EXISTS (
					SELECT 1 FROM folders f WHERE f.user_id = $1 AND COALESCE(f.slug, f.id::text) = $2 AND (
						EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id
							AND fc.conversation_id = c.id AND fc.assignment = 'include' AND fc.source = 'manual')
						OR (NOT EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id
							AND fc.conversation_id = c.id AND fc.assignment = 'exclude' AND fc.source = 'manual')
							AND (EXISTS (SELECT 1 FROM folder_conversations fc WHERE fc.folder_id = f.id
								AND fc.conversation_id = c.id AND fc.assignment = 'include' AND fc.source = 'automatic')
								OR (EXISTS (SELECT 1 FROM folder_rules r WHERE r.folder_id = f.id AND NOT r.exclude
									AND folder_rule_matches(c.id, r.field, r.value))
									AND NOT EXISTS (SELECT 1 FROM folder_rules r WHERE r.folder_id = f.id AND r.exclude
										AND folder_rule_matches(c.id, r.field, r.value)))))
					)
				)
			)
		) ORDER BY m.id`, userID, folderID, strings.TrimSpace(selection.AccountID), selection.UnreadOnly)
	return stringRows(rows, err, "list folder messages")
}

func (s *PostgresStore) TrashConversations(ctx context.Context, userID string, ids []string) error {
	if len(ids) == 0 || len(ids) > 100 {
		return errInvalid
	}
	transaction, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start conversation trash: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var owned int
	if err := transaction.QueryRow(ctx, `SELECT count(*) FROM conversations WHERE user_id = $1 AND id::text = ANY($2::text[])`, userID, ids).Scan(&owned); err != nil {
		return fmt.Errorf("check conversations for trash: %w", err)
	}
	if owned != len(ids) {
		return errNotFound
	}
	var sending bool
	if err := transaction.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM outbox
		WHERE user_id = $1 AND conversation_id::text = ANY($2::text[]) AND state IN ('waiting', 'sending'))`, userID, ids).Scan(&sending); err != nil {
		return fmt.Errorf("check conversation delivery before trash: %w", err)
	}
	if sending {
		return errPendingDelivery
	}
	if _, err := transaction.Exec(ctx, `UPDATE messages m SET provider_labels =
		array_append(array_remove(array_remove(array_remove(m.provider_labels, 'TRASH'), 'INBOX'), 'SPAM'), 'TRASH')
		FROM threads t, conversations c WHERE m.thread_id = t.id AND t.conversation_id = c.id
		AND c.user_id = $1 AND c.id::text = ANY($2::text[]) AND m.deleted_at IS NULL`, userID, ids); err != nil {
		return fmt.Errorf("store trashed conversations: %w", err)
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM read_state_jobs job USING messages m, threads t, conversations c
		WHERE job.message_id = m.id AND m.thread_id = t.id AND t.conversation_id = c.id
		AND c.user_id = $1 AND c.id::text = ANY($2::text[])`, userID, ids); err != nil {
		return fmt.Errorf("remove trashed read state jobs: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit conversation trash: %w", err)
	}
	for _, id := range ids {
		s.publish(userID, Event{Type: "conversation.trashed", ID: id})
	}
	return nil
}

func stringRows(rows pgx.Rows, err error, operation string) ([]string, error) {
	if err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	defer rows.Close()
	values := make([]string, 0)
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, fmt.Errorf("%s: %w", operation, err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	return values, nil
}

func (s *PostgresStore) message(ctx context.Context, userID, messageID string) (Message, error) {
	var message Message
	var body string
	err := s.pool.QueryRow(ctx, `SELECT m.id::text, COALESCE(m.provider_message_id, ''), COALESCE(t.provider_thread_id, ''),
		t.id::text, m.sender_kind, m.author_name, m.sender_address, m.recipient_addresses, m.cc_addresses, m.bcc_addresses,
		m.subject, m.sent_at, m.text_body, COALESCE(m.sanitized_html, ''),
		m.read_state, COALESCE(m.delivery_state, ''), m.unsubscribe_url, m.one_click_unsubscribe,
		COALESCE((SELECT contact.avatar_url FROM contacts contact JOIN contact_identities identity ON identity.contact_id = contact.id
			WHERE contact.user_id = c.user_id AND lower(identity.address) = lower(m.sender_address) AND contact.avatar_url <> '' LIMIT 1), '')
		FROM messages m JOIN threads t ON t.id = m.thread_id JOIN conversations c ON c.id = t.conversation_id
		WHERE c.user_id = $1 AND m.id::text = $2`, userID, messageID).Scan(
		&message.ID, &message.ProviderID, &message.ProviderThreadID, &message.ThreadID, &message.Sender,
		&message.Author, &message.Address, &message.Recipients, &message.CC, &message.BCC,
		&message.Topic, &message.SentAt, &body, &message.HTML, &message.ReadState, &message.Delivery,
		&message.UnsubscribeURL, &message.OneClick, &message.AvatarURL,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, errNotFound
	}
	if err != nil {
		return Message{}, fmt.Errorf("get message: %w", err)
	}
	message.Body = strings.Split(body, "\n")
	if message.Sender == "you" {
		message.ReadState = ""
	}
	return message, nil
}

func (s *PostgresStore) CreateAttachmentUpload(ctx context.Context, userID, name, contentType string, data []byte, inline bool) (Attachment, error) {
	name = strings.TrimSpace(name)
	contentType = strings.TrimSpace(contentType)
	if userID == "" || !validAttachmentUpload(name, contentType, data) || inline && !strings.HasPrefix(strings.ToLower(contentType), "image/") {
		return Attachment{}, errInvalid
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM attachment_uploads WHERE id IN (
		SELECT u.id FROM attachment_uploads u WHERE u.expires_at <= now()
		AND NOT EXISTS (SELECT 1 FROM drafts d WHERE u.id = ANY(d.attachment_upload_ids))
		AND NOT EXISTS (SELECT 1 FROM outbox o WHERE o.state IN ('waiting', 'sending') AND u.id = ANY(o.attachment_upload_ids))
		ORDER BY u.expires_at LIMIT 100
	)`); err != nil {
		return Attachment{}, fmt.Errorf("remove expired attachment uploads: %w", err)
	}
	var attachment Attachment
	err := s.pool.QueryRow(ctx, `INSERT INTO attachment_uploads (user_id, file_name, content_type, byte_size, content, is_inline)
		SELECT id, $2, $3, $4, $5, $6 FROM users WHERE id::text = $1
		RETURNING id::text, file_name, byte_size, content_type, is_inline`, userID, name, contentType, len(data), data, inline).Scan(
		&attachment.ID, &attachment.Name, &attachment.Size, &attachment.Type, &attachment.Inline)
	if errors.Is(err, pgx.ErrNoRows) {
		return Attachment{}, errInvalid
	}
	if err != nil {
		return Attachment{}, fmt.Errorf("store attachment upload: %w", err)
	}
	if attachment.Inline {
		attachment.ContentID = "kern-" + attachment.ID
	}
	return attachment, nil
}

type attachmentQueryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func loadAttachmentMetadata(ctx context.Context, queryer attachmentQueryer, userID string, ids []string) ([]Attachment, error) {
	if !validAttachmentIDs(ids) {
		return nil, errInvalid
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := queryer.Query(ctx, `SELECT id::text, file_name, byte_size, content_type, is_inline FROM attachment_uploads
		WHERE user_id::text = $1 AND id::text = ANY($2) AND (expires_at > now() OR EXISTS (
			SELECT 1 FROM drafts d WHERE d.user_id = attachment_uploads.user_id
			AND attachment_uploads.id = ANY(d.attachment_upload_ids)
		))`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("load attachment uploads: %w", err)
	}
	defer rows.Close()
	byID := make(map[string]Attachment, len(ids))
	var total int64
	for rows.Next() {
		var attachment Attachment
		if err := rows.Scan(&attachment.ID, &attachment.Name, &attachment.Size, &attachment.Type, &attachment.Inline); err != nil {
			return nil, fmt.Errorf("scan attachment upload: %w", err)
		}
		if attachment.Inline {
			attachment.ContentID = "kern-" + attachment.ID
		}
		total += attachment.Size
		byID[attachment.ID] = attachment
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load attachment uploads: %w", err)
	}
	if len(byID) != len(ids) || total > maxOutgoingAttachmentSize {
		return nil, errInvalid
	}
	attachments := make([]Attachment, 0, len(ids))
	for _, id := range ids {
		attachments = append(attachments, byID[id])
	}
	return attachments, nil
}

func (s *PostgresStore) SaveDraft(ctx context.Context, userID, conversationID string, draft Draft) (Draft, error) {
	draft.Subject = strings.TrimSpace(draft.Subject)
	draft.Body = strings.TrimSpace(draft.Body)
	draft.HTML = sanitizeEmailHTML(draft.HTML)
	if draft.AttachmentIDs == nil {
		draft.AttachmentIDs = make([]string, 0)
	}
	if conversationID == "" || len(draft.Subject) > 998 || len(draft.Body) > 1_000_000 || len(draft.HTML) > 1_000_000 || !validEnvelope(draft.Recipients, draft.CC, draft.BCC) {
		return Draft{}, errInvalid
	}
	if _, err := loadAttachmentMetadata(ctx, s.pool, userID, draft.AttachmentIDs); err != nil {
		return Draft{}, err
	}
	addresses := make([]string, 0, len(draft.Recipients))
	for _, recipient := range draft.Recipients {
		addresses = append(addresses, strings.ToLower(strings.TrimSpace(recipient.Address)))
	}
	ccAddresses := recipientAddresses(draft.CC)
	bccAddresses := recipientAddresses(draft.BCC)
	var savedAt time.Time
	err := s.pool.QueryRow(ctx, `WITH saved AS (INSERT INTO drafts (user_id, mail_account_id, conversation_id, thread_id, recipient_addresses, cc_addresses, bcc_addresses, subject, text_body, html_body, attachment_upload_ids)
		SELECT $1, a.id, c.id, t.id, $5, $6, $7, $8, $9, $10, $11 FROM mail_accounts a
		JOIN conversations c ON c.user_id = $1 AND c.id::text = $3
		LEFT JOIN threads t ON t.conversation_id = c.id AND t.id::text = $4
		WHERE a.user_id = $1 AND a.id::text = $2 AND ($4 = '' OR t.id IS NOT NULL)
		ON CONFLICT (user_id, conversation_id) WHERE conversation_id IS NOT NULL DO UPDATE SET
			mail_account_id = EXCLUDED.mail_account_id, thread_id = EXCLUDED.thread_id, recipient_addresses = EXCLUDED.recipient_addresses,
			cc_addresses = EXCLUDED.cc_addresses, bcc_addresses = EXCLUDED.bcc_addresses,
			subject = EXCLUDED.subject, text_body = EXCLUDED.text_body, html_body = EXCLUDED.html_body,
			attachment_upload_ids = EXCLUDED.attachment_upload_ids, updated_at = now(), revision = gen_random_uuid()
		WHERE $12 = '' OR drafts.revision::text = $12
		RETURNING updated_at, revision::text), refreshed AS (UPDATE attachment_uploads SET expires_at = now() + interval '24 hours'
			WHERE user_id = $1 AND id = ANY($11)) SELECT updated_at, revision FROM saved`, userID, draft.AccountID, conversationID, draft.ThreadID, addresses, ccAddresses, bccAddresses,
		draft.Subject, draft.Body, draft.HTML, draft.AttachmentIDs, draft.Revision).Scan(&savedAt, &draft.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		if draft.Revision != "" {
			return Draft{}, errConflict
		}
		return Draft{}, errInvalid
	}
	if err != nil {
		return Draft{}, fmt.Errorf("save draft: %w", err)
	}
	draft.ConversationID = conversationID
	draft.UpdatedAt = savedAt
	s.publish(userID, Event{Type: "draft.updated", ID: conversationID})
	return draft, nil
}

func (s *PostgresStore) StandaloneDraft(ctx context.Context, userID string) (Draft, error) {
	var draft Draft
	var recipients, cc, bcc []string
	err := s.pool.QueryRow(ctx, `SELECT id::text, mail_account_id::text, recipient_addresses, cc_addresses, bcc_addresses,
		subject, text_body, html_body, attachment_upload_ids::text[], updated_at, revision::text
		FROM drafts WHERE user_id::text = $1 AND conversation_id IS NULL`, userID).Scan(&draft.ID, &draft.AccountID, &recipients, &cc, &bcc,
		&draft.Subject, &draft.Body, &draft.HTML, &draft.AttachmentIDs, &draft.UpdatedAt, &draft.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return Draft{}, errNotFound
	}
	if err != nil {
		return Draft{}, fmt.Errorf("load standalone draft: %w", err)
	}
	draft.Recipients = recipientsFromAddresses(recipients)
	draft.CC = recipientsFromAddresses(cc)
	draft.BCC = recipientsFromAddresses(bcc)
	draft.Attachments, err = loadAttachmentMetadata(ctx, s.pool, userID, draft.AttachmentIDs)
	if err != nil {
		return Draft{}, err
	}
	return draft, nil
}

func (s *PostgresStore) SaveStandaloneDraft(ctx context.Context, userID string, draft Draft) (Draft, error) {
	draft.Subject = strings.TrimSpace(draft.Subject)
	draft.Body = strings.TrimSpace(draft.Body)
	draft.HTML = sanitizeEmailHTML(draft.HTML)
	if draft.AttachmentIDs == nil {
		draft.AttachmentIDs = make([]string, 0)
	}
	if len(draft.Subject) > 998 || len(draft.Body) > 1_000_000 || len(draft.HTML) > 1_000_000 || !validDraftEnvelope(draft.Recipients, draft.CC, draft.BCC) {
		return Draft{}, errInvalid
	}
	attachments, err := loadAttachmentMetadata(ctx, s.pool, userID, draft.AttachmentIDs)
	if err != nil {
		return Draft{}, err
	}
	addresses := recipientAddresses(draft.Recipients)
	ccAddresses := recipientAddresses(draft.CC)
	bccAddresses := recipientAddresses(draft.BCC)
	err = s.pool.QueryRow(ctx, `WITH saved AS (INSERT INTO drafts (user_id, mail_account_id, recipient_addresses, cc_addresses, bcc_addresses,
			subject, text_body, html_body, attachment_upload_ids)
		SELECT $1::uuid, a.id, $3, $4, $5, $6, $7, $8, $9 FROM mail_accounts a WHERE a.user_id = $1::uuid AND a.id::text = $2
		ON CONFLICT (user_id) WHERE conversation_id IS NULL DO UPDATE SET mail_account_id = EXCLUDED.mail_account_id,
			recipient_addresses = EXCLUDED.recipient_addresses, cc_addresses = EXCLUDED.cc_addresses, bcc_addresses = EXCLUDED.bcc_addresses,
			subject = EXCLUDED.subject, text_body = EXCLUDED.text_body, html_body = EXCLUDED.html_body,
			attachment_upload_ids = EXCLUDED.attachment_upload_ids, updated_at = now(), revision = gen_random_uuid()
		WHERE $10 = '' OR drafts.revision::text = $10
		RETURNING id::text, updated_at, revision::text), refreshed AS (UPDATE attachment_uploads SET expires_at = now() + interval '24 hours'
		WHERE user_id = $1::uuid AND id = ANY($9)) SELECT id, updated_at, revision FROM saved`, userID, draft.AccountID, addresses, ccAddresses,
		bccAddresses, draft.Subject, draft.Body, draft.HTML, draft.AttachmentIDs, draft.Revision).Scan(&draft.ID, &draft.UpdatedAt, &draft.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		if draft.Revision != "" {
			return Draft{}, errConflict
		}
		return Draft{}, errInvalid
	}
	if err != nil {
		return Draft{}, fmt.Errorf("save standalone draft: %w", err)
	}
	draft.ConversationID = ""
	draft.ThreadID = ""
	draft.Attachments = attachments
	s.publish(userID, Event{Type: "draft.standalone_updated", ID: draft.ID})
	return draft, nil
}

func recipientsFromAddresses(addresses []string) []Recipient {
	recipients := make([]Recipient, 0, len(addresses))
	for _, address := range addresses {
		recipients = append(recipients, Recipient{Address: address})
	}
	return recipients
}

func loadExistingOutgoing(ctx context.Context, transaction pgx.Tx, userID, submissionID string, fingerprint [32]byte) (OutgoingResult, bool, error) {
	var storedFingerprint []byte
	var state string
	err := transaction.QueryRow(ctx, `SELECT request_fingerprint, state FROM outbox
		WHERE user_id = $1 AND idempotency_key = $2`, userID, submissionID).Scan(&storedFingerprint, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return OutgoingResult{}, false, nil
	}
	if err != nil {
		return OutgoingResult{}, false, fmt.Errorf("load repeated outgoing request: %w", err)
	}
	if !bytes.Equal(storedFingerprint, fingerprint[:]) || state == "canceled" {
		return OutgoingResult{}, false, errConflict
	}
	var result OutgoingResult
	var message Message
	var body string
	err = transaction.QueryRow(ctx, `SELECT o.conversation_id::text, o.id::text, o.created_at, o.send_at,
		m.id::text, COALESCE(m.provider_message_id, ''), COALESCE(t.provider_thread_id, ''), t.id::text,
		m.sender_kind, m.author_name, m.sender_address, m.recipient_addresses, m.cc_addresses, m.bcc_addresses,
		m.subject, m.sent_at, m.text_body, COALESCE(m.sanitized_html, ''), COALESCE(m.delivery_state, '')
		FROM outbox o JOIN messages m ON m.id = o.message_id JOIN threads t ON t.id = m.thread_id
		WHERE o.user_id = $1 AND o.idempotency_key = $2`, userID, submissionID).Scan(
		&result.ConversationID, &result.OutboxID, &result.QueuedAt, &result.SendAt,
		&message.ID, &message.ProviderID, &message.ProviderThreadID, &message.ThreadID,
		&message.Sender, &message.Author, &message.Address, &message.Recipients, &message.CC, &message.BCC,
		&message.Topic, &message.SentAt, &body, &message.HTML, &message.Delivery)
	if errors.Is(err, pgx.ErrNoRows) {
		return OutgoingResult{}, false, errConflict
	}
	if err != nil {
		return OutgoingResult{}, false, fmt.Errorf("load repeated outgoing result: %w", err)
	}
	message.Body = strings.Split(body, "\n")
	rows, err := transaction.Query(ctx, `SELECT id::text, file_name, byte_size, content_type, is_inline, COALESCE(content_id, '')
		FROM attachments WHERE message_id = $1 ORDER BY id`, message.ID)
	if err != nil {
		return OutgoingResult{}, false, fmt.Errorf("load repeated outgoing attachments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var attachment Attachment
		if err := rows.Scan(&attachment.ID, &attachment.Name, &attachment.Size, &attachment.Type, &attachment.Inline, &attachment.ContentID); err != nil {
			return OutgoingResult{}, false, fmt.Errorf("scan repeated outgoing attachment: %w", err)
		}
		message.Attachments = append(message.Attachments, attachment)
	}
	if err := rows.Err(); err != nil {
		return OutgoingResult{}, false, fmt.Errorf("load repeated outgoing attachments: %w", err)
	}
	result.Message = message
	return result, true, nil
}

func (s *PostgresStore) CreateOutgoing(ctx context.Context, userID string, outgoing OutgoingMessage) (OutgoingResult, error) {
	outgoing.Subject = strings.TrimSpace(outgoing.Subject)
	outgoing.Body = strings.TrimSpace(outgoing.Body)
	outgoing.HTML = sanitizeEmailHTML(outgoing.HTML)
	draftBody, draftHTML := outgoing.Body, outgoing.HTML
	if outgoing.AttachmentIDs == nil {
		outgoing.AttachmentIDs = make([]string, 0)
	}
	if !validHeaderValue(outgoing.Subject) || len(outgoing.Subject) > 998 || outgoing.Body == "" || len(outgoing.Body) > 1_000_000 || len(outgoing.HTML) > 1_000_000 || !validEnvelope(outgoing.Recipients, outgoing.CC, outgoing.BCC) {
		return OutgoingResult{}, errInvalid
	}
	undoWindow, err := outgoingUndoWindow(outgoing.SendDelaySeconds)
	if err != nil {
		return OutgoingResult{}, err
	}
	if outgoing.SubmissionID == "" {
		outgoing.SubmissionID = newID("submission")
	}
	if !validSubmissionID(outgoing.SubmissionID) {
		return OutgoingResult{}, errInvalid
	}
	fingerprint, err := outgoingFingerprint(outgoing)
	if err != nil {
		return OutgoingResult{}, err
	}
	transaction, err := s.pool.Begin(ctx)
	if err != nil {
		return OutgoingResult{}, fmt.Errorf("start outgoing message: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	if _, err := transaction.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, userID+":"+outgoing.SubmissionID); err != nil {
		return OutgoingResult{}, fmt.Errorf("lock outgoing submission: %w", err)
	}
	if result, found, err := loadExistingOutgoing(ctx, transaction, userID, outgoing.SubmissionID, fingerprint); err != nil {
		return OutgoingResult{}, err
	} else if found {
		return result, nil
	}
	attachments, err := loadAttachmentMetadata(ctx, transaction, userID, outgoing.AttachmentIDs)
	if err != nil {
		return OutgoingResult{}, err
	}
	if _, err := transaction.Exec(ctx, `UPDATE attachment_uploads SET expires_at = now() + interval '24 hours'
		WHERE user_id = $1 AND id = ANY($2)`, userID, outgoing.AttachmentIDs); err != nil {
		return OutgoingResult{}, fmt.Errorf("retain outgoing attachments: %w", err)
	}
	var accountAddress, signature, signatureHTML string
	if err := transaction.QueryRow(ctx, `SELECT address, signature_text, signature_html FROM mail_accounts
		WHERE user_id = $1 AND id::text = $2`, userID, outgoing.AccountID).Scan(&accountAddress, &signature, &signatureHTML); errors.Is(err, pgx.ErrNoRows) {
		return OutgoingResult{}, errInvalid
	} else if err != nil {
		return OutgoingResult{}, fmt.Errorf("get sending account: %w", err)
	}
	if err := appendAccountSignature(&outgoing, signature, signatureHTML); err != nil {
		return OutgoingResult{}, err
	}
	conversationID := outgoing.ConversationID
	createdConversation := false
	if conversationID == "" {
		participants := append(append(append([]Recipient(nil), outgoing.Recipients...), outgoing.CC...), outgoing.BCC...)
		conversationID, createdConversation, err = createRecipientConversation(ctx, transaction, userID, outgoing.AccountID, participants)
		if err != nil {
			return OutgoingResult{}, err
		}
	} else {
		var exists bool
		if err := transaction.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM conversations WHERE user_id = $1 AND id::text = $2
		)`, userID, conversationID).Scan(&exists); err != nil {
			return OutgoingResult{}, fmt.Errorf("check outgoing conversation: %w", err)
		}
		if !exists {
			return OutgoingResult{}, errNotFound
		}
	}
	threadID := outgoing.ThreadID
	if threadID != "" {
		var exists bool
		if err := transaction.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM threads WHERE id::text = $1 AND conversation_id::text = $2
		)`, threadID, conversationID).Scan(&exists); err != nil {
			return OutgoingResult{}, fmt.Errorf("check outgoing thread: %w", err)
		}
		if !exists {
			return OutgoingResult{}, errInvalid
		}
	} else if err := transaction.QueryRow(ctx, `INSERT INTO threads (conversation_id, mail_account_id, subject, normalized_subject)
		VALUES ($1, $2, $3, lower($3)) RETURNING id::text`, conversationID, outgoing.AccountID, outgoing.Subject).Scan(&threadID); err != nil {
		return OutgoingResult{}, fmt.Errorf("create outgoing thread: %w", err)
	}
	var replyToID *string
	if outgoing.ReplyToID != "" {
		var resolved string
		err := transaction.QueryRow(ctx, `SELECT m.id::text FROM messages m JOIN threads t ON t.id = m.thread_id
			WHERE t.conversation_id::text = $1 AND (m.id::text = $2 OR m.provider_message_id = $2) LIMIT 1`,
			conversationID, outgoing.ReplyToID).Scan(&resolved)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return OutgoingResult{}, fmt.Errorf("resolve reply message: %w", err)
		}
		if err == nil {
			replyToID = &resolved
		}
	}
	addresses := make([]string, 0, len(outgoing.Recipients))
	for _, recipient := range outgoing.Recipients {
		addresses = append(addresses, strings.ToLower(strings.TrimSpace(recipient.Address)))
	}
	ccAddresses := recipientAddresses(outgoing.CC)
	bccAddresses := recipientAddresses(outgoing.BCC)
	var now time.Time
	if err := transaction.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return OutgoingResult{}, fmt.Errorf("get outgoing time: %w", err)
	}
	sendAt := now.Add(undoWindow)
	var messageID string
	if err := transaction.QueryRow(ctx, `INSERT INTO messages (
		thread_id, mail_account_id, sender_address, recipient_addresses, cc_addresses, bcc_addresses, subject, text_body, sanitized_html, sent_at, received_at,
		read_state, delivery_state, sender_kind, author_name
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''), $10, $10, 'read', 'waiting', 'you', 'You') RETURNING id::text`,
		threadID, outgoing.AccountID, accountAddress, addresses, ccAddresses, bccAddresses, outgoing.Subject, outgoing.Body, outgoing.HTML, now).Scan(&messageID); err != nil {
		return OutgoingResult{}, fmt.Errorf("create outgoing message: %w", err)
	}
	messageAttachments := make([]Attachment, 0, len(attachments))
	for _, attachment := range attachments {
		stored := attachment
		if err := transaction.QueryRow(ctx, `INSERT INTO attachments (
			message_id, provider_attachment_id, upload_id, file_name, content_type, byte_size, content_id, is_inline
		) VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8) RETURNING id::text`, messageID, "upload:"+attachment.ID,
			attachment.ID, attachment.Name, attachment.Type, attachment.Size, attachment.ContentID, attachment.Inline).Scan(&stored.ID); err != nil {
			return OutgoingResult{}, fmt.Errorf("attach outgoing file: %w", err)
		}
		messageAttachments = append(messageAttachments, stored)
	}
	recipientJSON, err := json.Marshal(outgoing.Recipients)
	if err != nil {
		return OutgoingResult{}, fmt.Errorf("encode outgoing recipients: %w", err)
	}
	ccJSON, err := json.Marshal(outgoing.CC)
	if err != nil {
		return OutgoingResult{}, fmt.Errorf("encode outgoing CC recipients: %w", err)
	}
	bccJSON, err := json.Marshal(outgoing.BCC)
	if err != nil {
		return OutgoingResult{}, fmt.Errorf("encode outgoing BCC recipients: %w", err)
	}
	var draftID, draftRevision string
	if outgoing.StandaloneDraft {
		err = transaction.QueryRow(ctx, `INSERT INTO drafts (
			user_id, mail_account_id, conversation_id, thread_id, recipient_addresses, cc_addresses, bcc_addresses,
			subject, text_body, html_body, attachment_upload_ids, updated_at
		) SELECT $1::uuid, a.id, NULL, NULL, $3, $4, $5, $6, $7, $8, $9, $10
			FROM mail_accounts a WHERE a.user_id = $1::uuid AND a.id::text = $2
		ON CONFLICT (user_id) WHERE conversation_id IS NULL DO UPDATE SET
			mail_account_id = EXCLUDED.mail_account_id, recipient_addresses = EXCLUDED.recipient_addresses,
			cc_addresses = EXCLUDED.cc_addresses, bcc_addresses = EXCLUDED.bcc_addresses,
			subject = EXCLUDED.subject, text_body = EXCLUDED.text_body, html_body = EXCLUDED.html_body,
			attachment_upload_ids = EXCLUDED.attachment_upload_ids, updated_at = EXCLUDED.updated_at, revision = gen_random_uuid()
		WHERE $11 = '' OR drafts.revision::text = $11
		RETURNING id::text, revision::text`, userID, outgoing.AccountID, addresses, ccAddresses, bccAddresses,
			outgoing.Subject, draftBody, draftHTML, outgoing.AttachmentIDs, now, outgoing.DraftRevision).Scan(&draftID, &draftRevision)
	} else {
		err = transaction.QueryRow(ctx, `INSERT INTO drafts (
			user_id, mail_account_id, conversation_id, thread_id, recipient_addresses, cc_addresses, bcc_addresses,
			subject, text_body, html_body, attachment_upload_ids, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (user_id, conversation_id) WHERE conversation_id IS NOT NULL DO UPDATE SET
			mail_account_id = EXCLUDED.mail_account_id, thread_id = EXCLUDED.thread_id,
			recipient_addresses = EXCLUDED.recipient_addresses, cc_addresses = EXCLUDED.cc_addresses,
			bcc_addresses = EXCLUDED.bcc_addresses, subject = EXCLUDED.subject,
			text_body = EXCLUDED.text_body, html_body = EXCLUDED.html_body,
			attachment_upload_ids = EXCLUDED.attachment_upload_ids, updated_at = EXCLUDED.updated_at, revision = gen_random_uuid()
		WHERE $13 = '' OR drafts.revision::text = $13
		RETURNING id::text, revision::text`, userID, outgoing.AccountID, conversationID, threadID, addresses, ccAddresses, bccAddresses,
			outgoing.Subject, draftBody, draftHTML, outgoing.AttachmentIDs, now, outgoing.DraftRevision).Scan(&draftID, &draftRevision)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if outgoing.DraftRevision != "" {
			return OutgoingResult{}, errConflict
		}
		return OutgoingResult{}, errInvalid
	}
	if err != nil {
		return OutgoingResult{}, fmt.Errorf("preserve outgoing draft: %w", err)
	}
	var outboxID string
	if err := transaction.QueryRow(ctx, `INSERT INTO outbox (
		user_id, mail_account_id, conversation_id, thread_id, reply_to_message_id, recipients, cc_recipients, bcc_recipients,
		subject, text_body, html_body, attachment_upload_ids, send_at, idempotency_key, message_id, created_conversation,
		draft_id, draft_revision, request_fingerprint
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19) RETURNING id::text`, userID, outgoing.AccountID, conversationID,
		threadID, replyToID, recipientJSON, ccJSON, bccJSON, outgoing.Subject, outgoing.Body, outgoing.HTML,
		outgoing.AttachmentIDs, sendAt, outgoing.SubmissionID, messageID, createdConversation, draftID, draftRevision, fingerprint[:]).Scan(&outboxID); err != nil {
		return OutgoingResult{}, fmt.Errorf("queue outgoing message: %w", err)
	}
	if _, err := transaction.Exec(ctx, `UPDATE conversations SET preview = $3, updated_at = $4,
		primary_mail_account_id = $5 WHERE user_id = $1 AND id::text = $2`, userID, conversationID, draftBody, now, outgoing.AccountID); err != nil {
		return OutgoingResult{}, fmt.Errorf("update outgoing conversation: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return OutgoingResult{}, fmt.Errorf("commit outgoing message: %w", err)
	}
	message := Message{ID: messageID, ThreadID: threadID, Sender: "you", Author: "You", Address: accountAddress,
		Recipients: addresses, CC: ccAddresses, BCC: bccAddresses,
		Topic: outgoing.Subject, SentAt: now, Body: strings.Split(outgoing.Body, "\n"), HTML: outgoing.HTML,
		Attachments: messageAttachments, Delivery: "waiting"}
	s.publish(userID, Event{Type: "outbox.created", ID: messageID})
	return OutgoingResult{ConversationID: conversationID, OutboxID: outboxID, QueuedAt: now, SendAt: sendAt, Message: message}, nil
}

func (s *PostgresStore) CancelOutgoing(ctx context.Context, userID, outboxID string) error {
	transaction, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start outgoing cancellation: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()
	var conversationID, messageID, threadID string
	var createdConversation bool
	err = transaction.QueryRow(ctx, `UPDATE outbox SET state = 'canceled', updated_at = now()
		WHERE user_id = $1 AND id::text = $2 AND state = 'waiting' AND send_at > now()
		RETURNING conversation_id::text, message_id::text, thread_id::text, created_conversation`, userID, outboxID).Scan(&conversationID, &messageID, &threadID, &createdConversation)
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if checkErr := transaction.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM outbox WHERE user_id = $1 AND id::text = $2)`, userID, outboxID).Scan(&exists); checkErr != nil {
			return fmt.Errorf("check outgoing message: %w", checkErr)
		}
		if !exists {
			return errNotFound
		}
		return errInvalid
	}
	if err != nil {
		return fmt.Errorf("cancel outgoing message: %w", err)
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM messages WHERE id = $1 AND delivery_state = 'waiting'`, messageID); err != nil {
		return fmt.Errorf("remove canceled message: %w", err)
	}
	var threadHasMessages bool
	if err := transaction.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM messages WHERE thread_id = $1)`, threadID).Scan(&threadHasMessages); err != nil {
		return fmt.Errorf("check canceled thread: %w", err)
	}
	if !threadHasMessages {
		if _, err := transaction.Exec(ctx, `UPDATE drafts SET thread_id = NULL
			WHERE user_id = $1 AND conversation_id = $2 AND thread_id = $3`, userID, conversationID, threadID); err != nil {
			return fmt.Errorf("detach canceled draft thread: %w", err)
		}
	}
	var movedStandaloneDraft bool
	if createdConversation {
		var hasMessages bool
		if err := transaction.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM messages m JOIN threads t ON t.id = m.thread_id
			WHERE t.conversation_id = $1 AND m.deleted_at IS NULL
		)`, conversationID).Scan(&hasMessages); err != nil {
			return fmt.Errorf("check canceled conversation: %w", err)
		}
		if !hasMessages {
			command, err := transaction.Exec(ctx, `INSERT INTO drafts (
				user_id, mail_account_id, conversation_id, thread_id, recipient_addresses, cc_addresses, bcc_addresses,
				subject, text_body, html_body, attachment_upload_ids, updated_at
			) SELECT user_id, mail_account_id, NULL, NULL, recipient_addresses, cc_addresses, bcc_addresses,
				subject, text_body, html_body, attachment_upload_ids, now()
				FROM drafts WHERE user_id = $1 AND conversation_id = $2
				ON CONFLICT (user_id) WHERE conversation_id IS NULL DO UPDATE SET
				mail_account_id = EXCLUDED.mail_account_id, thread_id = NULL,
				recipient_addresses = EXCLUDED.recipient_addresses, cc_addresses = EXCLUDED.cc_addresses,
				bcc_addresses = EXCLUDED.bcc_addresses, subject = EXCLUDED.subject,
				text_body = EXCLUDED.text_body, html_body = EXCLUDED.html_body,
				attachment_upload_ids = EXCLUDED.attachment_upload_ids, updated_at = EXCLUDED.updated_at`, userID, conversationID)
			if err != nil {
				return fmt.Errorf("restore standalone draft: %w", err)
			}
			movedStandaloneDraft = command.RowsAffected() > 0
			if _, err := transaction.Exec(ctx, `DELETE FROM drafts WHERE user_id = $1 AND conversation_id = $2`, userID, conversationID); err != nil {
				return fmt.Errorf("remove canceled conversation draft: %w", err)
			}
		}
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM threads WHERE id = $1 AND NOT EXISTS (
		SELECT 1 FROM messages WHERE thread_id = $1
	)`, threadID); err != nil {
		return fmt.Errorf("remove empty outgoing thread: %w", err)
	}
	if _, err := transaction.Exec(ctx, `UPDATE conversations c SET
		preview = COALESCE((SELECT left(m.text_body, 500) FROM messages m JOIN threads t ON t.id = m.thread_id
			WHERE t.conversation_id = c.id AND m.deleted_at IS NULL ORDER BY m.sent_at DESC, m.id DESC LIMIT 1), ''),
		updated_at = COALESCE((SELECT max(m.sent_at) FROM messages m JOIN threads t ON t.id = m.thread_id
			WHERE t.conversation_id = c.id AND m.deleted_at IS NULL), c.updated_at)
		WHERE c.user_id = $1 AND c.id = $2`, userID, conversationID); err != nil {
		return fmt.Errorf("restore outgoing conversation: %w", err)
	}
	if _, err := transaction.Exec(ctx, `DELETE FROM conversations c WHERE c.user_id = $1 AND c.id = $2
		AND NOT EXISTS (SELECT 1 FROM threads t JOIN messages m ON m.thread_id = t.id WHERE t.conversation_id = c.id)
		AND NOT EXISTS (SELECT 1 FROM drafts d WHERE d.conversation_id = c.id)`, userID, conversationID); err != nil {
		return fmt.Errorf("remove empty outgoing conversation: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit outgoing cancellation: %w", err)
	}
	s.publish(userID, Event{Type: "outbox.canceled", ID: messageID})
	if movedStandaloneDraft {
		s.publish(userID, Event{Type: "draft.standalone_updated", ID: conversationID})
	}
	return nil
}

func createRecipientConversation(ctx context.Context, transaction pgx.Tx, userID, accountID string, recipients []Recipient) (string, bool, error) {
	names := make([]string, 0, len(recipients))
	addresses := make([]string, 0, len(recipients))
	namesByAddress := make(map[string]string, len(recipients))
	for _, recipient := range recipients {
		address := strings.ToLower(strings.TrimSpace(recipient.Address))
		name := strings.TrimSpace(recipient.Name)
		if name == "" {
			name = address
		}
		names = append(names, name)
		addresses = append(addresses, address)
		namesByAddress[address] = name
	}
	displayName := strings.Join(names, ", ")
	kind := "person"
	if len(recipients) > 1 {
		kind = "group"
	}
	var conversationID string
	keyAddresses := append([]string(nil), addresses...)
	sort.Strings(keyAddresses)
	participantKey := strings.Join(keyAddresses, "\x1f")
	created := true
	err := transaction.QueryRow(ctx, `INSERT INTO conversations (
		user_id, kind, display_name, primary_mail_account_id, display_address, initials, color, participant_key
	) VALUES ($1, $2, $3, $4, $5, $6, '#5f6f78', $7)
	ON CONFLICT (user_id, participant_key) WHERE participant_key <> '' DO NOTHING
	RETURNING id::text`, userID, kind, displayName, accountID, strings.Join(addresses, ", "), initials(displayName),
		participantKey).Scan(&conversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		created = false
		err = transaction.QueryRow(ctx, `SELECT id::text FROM conversations WHERE user_id = $1 AND participant_key = $2`,
			userID, participantKey).Scan(&conversationID)
	}
	if err != nil {
		return "", false, fmt.Errorf("create recipient conversation: %w", err)
	}
	for _, address := range addresses {
		if err := ensureConversationParticipant(ctx, transaction, userID, conversationID, address, namesByAddress[address]); err != nil {
			return "", false, err
		}
	}
	if _, err := transaction.Exec(ctx, `INSERT INTO folder_conversations (folder_id, conversation_id, assignment)
		SELECT id, $2, 'include' FROM folders WHERE user_id = $1 AND slug = 'people'
		ON CONFLICT (folder_id, conversation_id) DO UPDATE SET assignment = 'include'`, userID, conversationID); err != nil {
		return "", false, fmt.Errorf("add recipient conversation to people: %w", err)
	}
	return conversationID, created, nil
}

func (s *PostgresStore) Subscribe(userID string) (<-chan Event, func()) {
	channel := make(chan Event, 16)
	s.mu.Lock()
	s.subscribers[channel] = userID
	s.mu.Unlock()
	return channel, func() {
		s.mu.Lock()
		delete(s.subscribers, channel)
		close(channel)
		s.mu.Unlock()
	}
}

func (s *PostgresStore) publish(userID string, event Event) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for channel, subscriberUserID := range s.subscribers {
		if subscriberUserID != userID {
			continue
		}
		select {
		case channel <- event:
		default:
		}
	}
}
