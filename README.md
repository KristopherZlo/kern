# Kern

Kern groups email by conversation and topic. It supports Gmail through the Gmail API and Outlook through Microsoft Graph. IMAP accounts are not supported yet.

## Run with your Gmail account

Install and start Docker Desktop (Linux containers). Install Node.js 20 or later. A local Go installation is not needed for this Docker setup.

1. Run `npm run setup` in the project directory. This creates an ignored `.env` with a random database password and credential encryption key. It never replaces an existing file. Keep this file private and retain the key when you update or restore Kern.
2. In [Google Cloud](https://console.cloud.google.com/), create a project and enable the Gmail API and People API. Configure the [OAuth consent screen](https://developers.google.com/workspace/guides/configure-oauth-consent). For personal Gmail, select External and add your address as a test user.
3. Create an OAuth client of type **Web application**. Add this exact authorized redirect URI:

   ```text
   http://localhost:8080/api/v1/auth/google/callback
   ```

   Kern requests `openid`, `email`, `profile`, `https://www.googleapis.com/auth/gmail.modify`, and `https://www.googleapis.com/auth/contacts.readonly`. Add these scopes to the consent screen. The contacts scope lets Kern show Google contact photos. See the [Google web server OAuth guide](https://developers.google.com/identity/protocols/oauth2/web-server).

4. Open `.env` locally and fill in `GOOGLE_OAUTH_CLIENT_ID` and `GOOGLE_OAUTH_CLIENT_SECRET`. Keep the generated database password and credential key.
5. Run `docker compose up -d --build --wait`.
6. Open <http://localhost:8080> and select **Continue with Google**. Grant Gmail access. Kern applies migrations and starts synchronization automatically.

Compose loads `.env` and passes settings to the server. The Go executable itself does not read `.env`. Use `localhost` consistently during sign-in.

Both ports bind only to this computer. Data remains in the `kern_postgres` Docker volume when containers stop. Use `docker compose stop` to stop Kern and `docker compose up -d` to start it. Do not use `docker compose down -v` unless you intend to delete the database.

Check startup with `docker compose ps` and `docker compose logs --tail 50 app`. For a failed Google login, check the credentials, redirect URI, test-user list, and Gmail API configuration.

Google External apps in Testing have a [seven-day refresh-token lifetime](https://developers.google.com/identity/protocols/oauth2). Reconnect when access expires. Public distribution has [restricted-scope verification requirements and personal-use exceptions](https://developers.google.com/identity/protocols/oauth2/production-readiness/restricted-scope-verification).

If an account was connected before contact photos were added, select **Add Google account** in Settings and choose the same account again to grant the contacts scope. Kern uses generated initials and stable colors when Google has no contact photo.

## Use an Outlook account

You can sign in to Kern with Outlook or Microsoft 365. After you sign in, you can connect another Google or Microsoft mailbox in Settings → Accounts.

1. In the [Microsoft Entra admin center](https://entra.microsoft.com/), create an app registration that accepts personal Microsoft accounts and the organizational accounts you want to support.
2. Add this Web redirect URI:

   ```text
   http://localhost:8080/api/v1/auth/microsoft/callback
   ```

3. Add delegated Microsoft Graph permissions `User.Read`, `Mail.ReadWrite`, and `Mail.Send`. Kern also requests `openid`, `profile`, `email`, and `offline_access` during authorization.
4. Create a client secret. Set `MICROSOFT_OAUTH_CLIENT_ID` and `MICROSOFT_OAUTH_CLIENT_SECRET` in `.env`, then rebuild the app container.

Kern imports Microsoft folders through per-folder Graph delta cursors. It requests attachment metadata with a message and downloads attachment bytes only when you open the attachment.

## Create test accounts

Use separate mailboxes that do not contain important mail.

- For Google, create a separate Gmail account and add its address under Google Auth Platform → Audience → Test users. Keep the app in Testing while you develop it.
- For Microsoft, create a personal Outlook.com account and use it instead of a school or company account. An organization can require administrator approval even when you own the app registration.

Send test messages between these two accounts. This checks inbound synchronization, replies, delivery, read state, folders, spam, and attachments without using your primary mailbox.

## Check real mail

The server checks new mail every two minutes and imports up to 100 older messages per pass. It saves import progress between passes and restarts. A resumed presence scan does not download messages that Kern already stores. Settings shows when history is still importing. Search covers the mail imported so far. The Sync button starts another pass.

Conversation lists, search results, and message history load 50 items at a time. Reaching the end of a list or the top of a conversation loads the next page automatically. Conversation search and the Shared content panel cover loaded messages; global search covers all imported mail. Offline reading keeps the most recent page of each cached view.

On desktop, drag the dividers beside the conversation list or Shared content panel to resize them. Double-click a divider to restore its default width.

Click **Search mail** or press **Ctrl+K** (Cmd+K on macOS) to open mail search. Use the arrow keys to select a result, Enter to open it, and Escape to close search. Spam shows only messages with Gmail's spam label; other messages from the same sender remain in normal mail.

Email text follows the selected theme. Kern keeps safe sizes and spacing from HTML mail, including image widths. Kern blocks remote images until you select **Load external images** for that message. After an upgrade, the server re-imports existing Gmail messages in bounded passes so older mail gets the improved layout.

The Translate action uses the browser's built-in translation service when it is available. Other browsers offer an explicit Google Translate link instead of sending message text automatically.

Messages with a safe `List-Unsubscribe` header show **Unsubscribe** beside the sender. Kern confirms the action, sends verified one-click requests without browser credentials, and otherwise opens the sender's HTTPS unsubscribe page.

- Confirm a successful sync in Settings → Accounts.
- Open a received message and its attachments.
- Send to an address you control. Confirm the review, wait for provider acceptance, and check the recipient's mailbox.
- Reply from that mailbox and refresh the account in Kern.
- Check Undo during the ten-second delay. The message must remain a draft.
- Write a draft offline, reconnect, and reload. Confirm that its text returns.
- Restart the containers and confirm that the account and draft remain available.

## Run a demo for development

Install Node.js 20 or later and Go 1.26 or later.

1. Install the client packages:

   ```powershell
   npm ci
   ```

2. Start the API in one terminal:

   ```powershell
   cd server
   $env:KERN_ENV="development"
   go run .
   ```

3. Start the client in another terminal:

   ```powershell
   npm run dev -- --host localhost --port 5173 --strictPort
   ```

4. Open `http://localhost:5173`.

The client uses local demo data when the API is unavailable. Demo mode does not send email.

Without `DATABASE_URL`, the development server uses temporary data in memory. If Go is installed in this project's `.tools` directory, add that directory's `go/bin` to your terminal's PATH first.

For source development with real mail, start PostgreSQL with Compose, pass database and provider settings to the Go process, and set `KERN_APP_URL=http://localhost:5173/`. Keep registered callbacks on port 8080.

## Use a server with HTTPS

Use the same image and database behind an HTTPS reverse proxy. Set `KERN_ENV=production`, `KERN_APP_URL=https://your-domain/`, and provider callback URLs under that domain. Register `GOOGLE_OAUTH_REDIRECT_URL=https://your-domain/api/v1/auth/google/callback` with Google and `MICROSOFT_OAUTH_REDIRECT_URL=https://your-domain/api/v1/auth/microsoft/callback` with Microsoft when Outlook support is enabled. Keep application and database ports private. Forward requests to Kern and disable buffering for `/api/v1/events`.

Production requires PostgreSQL, at least one mail provider OAuth configuration, the credential key, and a built frontend. The image sets `KERN_WEB_ROOT=/app/web`. Back up PostgreSQL and the credential key together; the database alone cannot restore provider access. Test restoration before relying on a backup.

Before public production, complete these Google Cloud tasks:

1. Use separate Google Cloud projects for development and production.
2. Set the production app audience and publish its branding.
3. Register only the HTTPS callback for each production domain.
4. Declare only the five scopes listed in the setup steps on the Data Access page.
5. Submit the production app for brand and data-access verification.
6. Keep the project owner, support address, privacy policy, and contact information current.

The `gmail.modify` scope is a [restricted Gmail scope](https://developers.google.com/workspace/gmail/api/auth/scopes). Kern stores Gmail data on its server. If no exception applies, complete the [restricted-scope review and security assessment](https://developers.google.com/identity/protocols/oauth2/production-readiness/restricted-scope-verification) before public use.

Push notifications are optional. With Go installed, run `go run ./cmd/keygen` from `server`. Add the generated `KERN_VAPID_PUBLIC_KEY`, `KERN_VAPID_PRIVATE_KEY`, and `KERN_VAPID_SUBJECT=mailto:your-address` to `.env`, then recreate the app container. Keep the existing credential key. Enable notifications in Settings. PWA installation and service-worker caching use the built frontend, not the Vite development server.

## Checks

```powershell
npm test
npm run build
cd server
go test ./...
go vet ./...
```

Set `KERN_TEST_DATABASE_URL` to a separate PostgreSQL test database to run database, OAuth, synchronization, and outbox integration checks. Otherwise those checks are skipped. CI runs them against a temporary PostgreSQL service.
