import { randomBytes } from 'node:crypto'
import { writeFileSync } from 'node:fs'

try {
  writeFileSync('.env', `# Keep this file private. Keep the credential key when you update Kern.
KERN_POSTGRES_PASSWORD=${randomBytes(24).toString('hex')}
KERN_CREDENTIAL_KEY=${randomBytes(32).toString('base64')}
GOOGLE_OAUTH_CLIENT_ID=
GOOGLE_OAUTH_CLIENT_SECRET=
MICROSOFT_OAUTH_CLIENT_ID=
MICROSOFT_OAUTH_CLIENT_SECRET=
KERN_ENV=development
KERN_APP_URL=http://127.0.0.1:8080/
GOOGLE_OAUTH_REDIRECT_URL=http://127.0.0.1:8080/api/v1/auth/google/callback
MICROSOFT_OAUTH_REDIRECT_URL=http://127.0.0.1:8080/api/v1/auth/microsoft/callback
`, { flag: 'wx', mode: 0o600 })
  console.log('Created .env. Add Google OAuth credentials and optional Microsoft OAuth credentials, then run docker compose up -d --build.')
} catch (error) {
  if (error.code !== 'EEXIST') throw error
  console.log('Kept the existing .env file and its keys.')
}
