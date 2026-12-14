import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

// The application's identity is defined once (app.json) and written to .env by scripts/init.sh.
function readEnv(): Record<string, string> {
  const values: Record<string, string> = {}
  for (const line of readFileSync(resolve(import.meta.dirname, '../../.env'), 'utf8').split('\n')) {
    const match = /^([A-Z_][A-Z0-9_]*)=(.*)$/.exec(line)
    if (match) values[match[1]] = match[2].replace(/^"(.*)"$/, '$1')
  }
  return values
}

const env = readEnv()

export const app = {
  name: env.APP_NAME,
  displayName: env.APP_DISPLAY_NAME,
  ident: env.APP_NAME.replaceAll('-', '_'),
}
