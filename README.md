# Kern Mail

Kern is an email client that groups email by person and topic.

The current build contains the web MVP. It has a responsive PWA client, a Go API, Google OAuth, and Gmail synchronization.

The MVP also supports folders, search, attachments, offline reading, synchronized drafts, Web Push, and a ten-second send cancellation window.

The API uses PostgreSQL when `DATABASE_URL` is set. Development can use memory, but Google OAuth and Gmail synchronization require PostgreSQL.

## Requirements

- Node.js 20 or later.
- Go 1.26 or later.
- Docker, if you want persistent local data.

## Run the application

Start the API:

```text
cd server
$env:KERN_ENV="development"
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
$env:DATABASE_URL="postgres://kern:<strong-local-password>@127.0.0.1:5432/kern?sslmode=disable"
$env:KERN_ENV="development"
```

The API applies pending migrations during startup. It creates the development user and the system folders when they do not exist. Development mode enables the local sign-in endpoint and permits cookies over local HTTP. Do not use development mode in a deployed environment.

## Configure Google OAuth

Create a Web application OAuth client in Google Cloud. Enable the Gmail API. Add this development redirect URI:

```text
http://127.0.0.1:8080/api/v1/auth/google/callback
```

Set these ignored environment values in the API terminal:

```text
$env:GOOGLE_OAUTH_CLIENT_ID="<client-id>"
$env:GOOGLE_OAUTH_CLIENT_SECRET="<client-secret>"
$env:GOOGLE_OAUTH_REDIRECT_URL="http://127.0.0.1:8080/api/v1/auth/google/callback"
$env:KERN_APP_URL="http://127.0.0.1:5173/"
$env:KERN_CREDENTIAL_KEY="<base64-encoded-32-byte-key>"
```

The server requests offline access and the Gmail modify scope. It encrypts provider tokens with AES-GCM before it stores them. Production requires Google OAuth configuration, HTTPS, and secure cookies.

The backend synchronizes up to 200 recent messages after the first connection. It then uses Gmail history changes every two minutes. You can change these resource limits:

```text
$env:KERN_SYNC_MESSAGE_LIMIT="200"
$env:KERN_SYNC_INTERVAL="2m"
```

The message limit must be from 1 through 2000. The synchronization interval must be at least one minute.

## Configure Web Push

Generate the credential key and the VAPID key pair:

```text
cd server
go run ./cmd/keygen
```

Copy the three output values to the production environment. Also set the VAPID subject:

```text
KERN_VAPID_SUBJECT=mailto:admin@example.com
```

The API does not start when only part of the VAPID configuration is present.

## Build the production image

Build the image:

```text
docker build -t kern-mail .
```

Set these required production values in an ignored environment file:

```text
DATABASE_URL=<postgresql-url-with-tls>
GOOGLE_OAUTH_CLIENT_ID=<client-id>
GOOGLE_OAUTH_CLIENT_SECRET=<client-secret>
GOOGLE_OAUTH_REDIRECT_URL=https://mail.example.com/api/v1/auth/google/callback
KERN_APP_URL=https://mail.example.com/
KERN_CREDENTIAL_KEY=<generated-key>
KERN_VAPID_PUBLIC_KEY=<generated-public-key>
KERN_VAPID_PRIVATE_KEY=<generated-private-key>
KERN_VAPID_SUBJECT=mailto:admin@example.com
```

Start the image behind an HTTPS reverse proxy:

```text
docker run --rm --env-file .env -p 127.0.0.1:8080:8080 kern-mail
```

Forward the public origin to port 8080. Do not expose the container through plain HTTP.

The image serves the PWA and the API from one origin. The server applies database migrations before it accepts traffic.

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
