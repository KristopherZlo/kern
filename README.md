# Kern Mail

Kern is an email client that groups email by person and topic.

The current build contains the first working vertical slice. It has a responsive PWA client, a Go API, live update events, synchronized draft state, explicit message read states, folders, archive, spam, search, and an outbox contract.

Google OAuth and Gmail synchronization are not connected yet. The development API uses memory and resets its data when it stops. The PostgreSQL schema is available in `server/migrations`.

## Requirements

- Node.js 20 or later.
- Go 1.26 or later.
- Docker, if you want to inspect the PostgreSQL schema.

## Run the application

Start the API:

```text
cd server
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

The current Go server does not read PostgreSQL yet. This command creates the first schema for inspection and the next persistence slice.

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
