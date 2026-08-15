# Kern Mail

Kern is an email client that groups email by person and topic.

The current build contains the first working vertical slice. It has a responsive PWA client, a Go API, device sessions, Google OAuth, Gmail synchronization and sending, live update events, synchronized draft state, explicit message read states, folders, archive, spam, search, and a server-timed outbox with a ten-second cancellation window.

The API uses PostgreSQL when `DATABASE_URL` is set. Development can use memory, but Google OAuth and Gmail synchronization require PostgreSQL.

## Requirements

- Node.js 20 or later.
- Go 1.26 or later.
- Docker, if you want persistent local data.

## Run the application

Start the API:

```text
cd server
KERN_ENV=development
go run .
```

Start the client in a second terminal:

```text
npm install
npm run dev
```

Open `http://127.0.0.1:5173`.

If the API is not available, the client uses local demo data. Demo mode does not send real email.

## Start PostgreSQL

Create an ignored `.env` file in the repository root:

```text
KERN_POSTGRES_PASSWORD=<strong-local-password>
```

Then start the database:

```text
docker compose up -d postgres
```

Set the database URL before you start the API:

```text
DATABASE_URL=postgres://kern:<strong-local-password>@127.0.0.1:5432/kern?sslmode=disable
KERN_ENV=development
```

The API applies pending migrations during startup. It creates the development user and the system folders when they do not exist. Development mode enables the local sign-in endpoint and permits cookies over local HTTP. Do not use development mode in a deployed environment.

## Configure Google OAuth

Create a Web application OAuth client in Google Cloud. Enable the Gmail API. Add this development redirect URI:

```text
http://127.0.0.1:8080/api/v1/auth/google/callback
```

Set these ignored environment values:

```text
GOOGLE_OAUTH_CLIENT_ID=<client-id>
GOOGLE_OAUTH_CLIENT_SECRET=<client-secret>
GOOGLE_OAUTH_REDIRECT_URL=http://127.0.0.1:8080/api/v1/auth/google/callback
KERN_APP_URL=http://127.0.0.1:5173/
KERN_CREDENTIAL_KEY=<base64-encoded-32-byte-key>
```

The server requests offline access and the Gmail modify scope. It encrypts provider tokens with AES-GCM before it stores them. Production requires Google OAuth configuration, HTTPS, and secure cookies.

The backend synchronizes up to 200 recent messages after the first connection. It then uses Gmail history changes every two minutes. You can change these resource limits:

```text
KERN_SYNC_MESSAGE_LIMIT=200
KERN_SYNC_INTERVAL=2m
```

The message limit must be from 1 through 2000. The synchronization interval must be at least one minute.

## Check the code

Check the client:

```text
npm run build
```

Check the API:

```text
cd server
go test ./...
go vet ./...
```

Set `KERN_TEST_DATABASE_URL` to include PostgreSQL integration tests. Tests create an isolated user and remove this user after the test.
