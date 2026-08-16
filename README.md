# Kern Mail

Kern is an email client that groups messages by conversation and topic. The interface keeps reading and writing at the center.

## Run locally

Install Node.js 20 or later and Go 1.26 or later.

1. Install the client packages:

   ```powershell
   npm install
   ```

2. Start the API in one terminal:

   ```powershell
   cd server
   $env:KERN_ENV="development"
   go run .
   ```

3. Start the client in another terminal:

   ```powershell
   npm run dev
   ```

4. Open `http://127.0.0.1:5173`.

The client uses local demo data when the API is unavailable. Demo mode does not send email.
