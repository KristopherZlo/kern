import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdtempSync, readFileSync, rmSync, rmdirSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import test from 'node:test'

test('setup creates private keys without printing or replacing them', () => {
  const directory = mkdtempSync(join(tmpdir(), 'kern-setup-'))
  try {
    const script = fileURLToPath(new URL('../scripts/setup.mjs', import.meta.url))
    const run = () => spawnSync(process.execPath, [script], { cwd: directory, encoding: 'utf8' })
    const first = run()
    assert.equal(first.status, 0, first.stderr)
    const configuration = readFileSync(join(directory, '.env'), 'utf8')
    const key = configuration.match(/^KERN_CREDENTIAL_KEY=(.+)$/m)[1]
    const password = configuration.match(/^KERN_POSTGRES_PASSWORD=(.+)$/m)[1]
    assert.equal(Buffer.from(key, 'base64').length, 32)
    assert.match(password, /^[a-f0-9]{48}$/)
    assert.equal(first.stdout.includes(key) || first.stdout.includes(password), false)
    assert.equal(run().status, 0)
    assert.equal(readFileSync(join(directory, '.env'), 'utf8'), configuration)
  } finally {
    rmSync(join(directory, '.env'), { force: true })
    rmdirSync(directory)
  }
})
