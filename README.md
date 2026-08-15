# Kern Mail

Kern is an email client that groups email by person and topic.

The current build contains the first working vertical slice. It has a responsive PWA client, a Go API, live update events, synchronized draft state, explicit message read states, folders, archive, spam, search, and an outbox contract.

Google OAuth and Gmail synchronization are not connected yet. The API uses PostgreSQL when `DATABASE_URL` is set. Without this variable, the development API uses memory and resets its data when it stops.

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
