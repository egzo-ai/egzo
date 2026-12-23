// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

import assert from 'node:assert/strict'
import { readFileSync, mkdtempSync, mkdirSync, writeFileSync, rmSync } from 'node:fs'
import http from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import test from 'node:test'

// Load the real extension.js with its socket placeholder replaced and the real mapping module beside it, as egzo writes both files. The
// directory is also the home, with egzo's main session in .egzo/main-session.
async function loadExtension(socketPath, main = 'egzo-main') {
  const dir = mkdtempSync(join(tmpdir(), 'egzo-pi-ext-'))
  mkdirSync(join(dir, '.egzo'))
  writeFileSync(join(dir, '.egzo', 'main-session'), main + '\n')
  const home = process.env.HOME
  const extension = readFileSync(new URL('./extension.js', import.meta.url), 'utf8').replace(
    "'__EGZO_SOCKET__'",
    JSON.stringify(socketPath),
  )
  writeFileSync(join(dir, 'egzo-ahp.js'), extension)
  writeFileSync(join(dir, 'egzo-ahp-mapping.mjs'), readFileSync(new URL('./mapping.mjs', import.meta.url)))
  try {
    process.env.HOME = dir
    const mod = await import(pathToFileURL(join(dir, 'egzo-ahp.js')).href)
    process.env.HOME = home
    const handlers = new Map()
    const sent = []
    const pi = {
      on(name, fn) {
        handlers.set(name, fn)
      },
      getSessionName() {},
      sendUserMessage(text, options) {
        sent.push({ text, options })
      },
    }
    mod.default(pi)
    return { handlers, dir, sent }
  } catch (err) {
    process.env.HOME = home
    rmSync(dir, { recursive: true, force: true })
    throw err
  }
}

// A fake helper on a Unix socket: POST /events collects the events; GET /commands hands out the commands after the one asked for, as the helper does.
async function fakeHelper(socketPath, commands = []) {
  const events = []
  const pending = new Set()
  const server = http.createServer((req, res) => {
    if (req.method === 'POST' && req.url === '/events') {
      let body = ''
      req.on('data', (chunk) => (body += chunk))
      req.on('end', () => {
        const batch = JSON.parse(body)
        res.writeHead(204)
        res.end(() => {
          events.push(...batch.events)
        })
      })
      return
    }
    if (req.method === 'GET' && req.url.startsWith('/commands')) {
      const after = Number(new URL(req.url, 'http://helper').searchParams.get('after') ?? 0)
      const handed = commands.filter((c) => c.n > after)
      if (handed.length === 0) {
        setTimeout(() => {
          if (!res.writableEnded) {
            res.writeHead(503)
            res.end()
          }
        }, 200)
        return
      }
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ epoch: 'e1', commands: handed }))
      return
    }
    res.writeHead(404)
    res.end()
  })
  server.on('connection', (socket) => {
    pending.add(socket)
    socket.on('close', () => pending.delete(socket))
  })
  await new Promise((resolve) => server.listen(socketPath, resolve))
  return {
    events,
    async close() {
      server.closeAllConnections?.()
      for (const socket of pending) socket.destroy()
      await new Promise((resolve) => server.close(resolve))
    },
    async waitFor(check, seconds = 2) {
      const deadline = Date.now() + seconds * 1000
      while (Date.now() < deadline) {
        const found = events.find(check)
        if (found) {
          await new Promise((resolve) => setTimeout(resolve, 10))
          return found
        }
        await new Promise((resolve) => setTimeout(resolve, 10))
      }
      throw new Error('timed out; events: ' + JSON.stringify(events))
    },
  }
}

async function withExtension(commands, run) {
  const socketPath = join(tmpdir(), `egzo-pi-ext-${process.pid}-${Math.random().toString(36).slice(2)}.sock`)
  const helper = await fakeHelper(socketPath, commands)
  const loaded = await loadExtension(socketPath)
  try {
    await run(helper, loaded)
  } finally {
    await helper.close()
    rmSync(loaded.dir, { recursive: true, force: true })
  }
}

const ctx = {
  hasUI: true,
  isIdle: () => true,
  abort() {},
  sessionManager: { getSessionId: () => 'egzo-main', getSessionName: () => undefined },
}

test('the extension gates no tool call: pi has no approval prompts, and egzo adds none', async () => {
  await withExtension([], async (_helper, { handlers }) => {
    assert.equal(handlers.has('tool_call'), false)
  })
})

test('a session start reports ready, and a prompt command from the helper is sent to pi and acknowledged', async () => {
  await withExtension([{ n: 1, op: 'prompt', text: 'hello' }], async (helper, { handlers, sent }) => {
    await handlers.get('session_start')({}, ctx)
    const ready = await helper.waitFor((e) => e.kind === 'ready')
    assert.equal(ready.session, 'egzo-main')
    assert.equal(ready.provider, 'pi')
    const result = await helper.waitFor((e) => e.kind === 'commandResult')
    assert.deepEqual([result.n, result.ok, result.epoch], [1, true, 'e1'])
    assert.deepEqual(sent, [{ text: 'hello', options: undefined }])
    await handlers.get('session_shutdown')({ reason: 'quit' })
    await helper.waitFor((e) => e.kind === 'sessionEnd')
  })
})

test('a session shutdown reports the end of the session', async () => {
  await withExtension([], async (helper, { handlers }) => {
    await handlers.get('session_start')({}, ctx)
    await handlers.get('session_shutdown')({ reason: 'quit' })
    const ended = await helper.waitFor((e) => e.kind === 'sessionEnd')
    assert.equal(ended.reason, 'quit')
  })
})

test('another session than the main one is not reported, and the main one is again when pi comes back to it', async () => {
  const commands = []
  await withExtension(commands, async (helper, { handlers, sent }) => {
    await handlers.get('session_start')({}, ctx)
    await helper.waitFor((e) => e.kind === 'ready')
    // /new: pi ends the main session's runtime and starts another
    await handlers.get('session_shutdown')({ reason: 'new' })
    await helper.waitFor((e) => e.kind === 'sessionEnd' && e.reason === 'new')
    const other = { ...ctx, sessionManager: { getSessionId: () => 'another', getSessionName: () => undefined } }
    const seen = helper.events.length
    sent.length = 0
    await handlers.get('session_start')({ reason: 'new' }, other)
    commands.push({ n: 1, op: 'prompt', text: 'for the main session' })  // a prompt from the hub meanwhile
    await handlers.get('before_agent_start')({ messageType: 'user', prompt: 'typed in the other session' })
    await handlers.get('agent_start')({})
    await handlers.get('agent_settled')({ aborted: false })
    await handlers.get('session_shutdown')({ reason: 'resume' })
    await new Promise((resolve) => setTimeout(resolve, 300))
    assert.deepEqual(helper.events.slice(seen), [], 'nothing of the other session reaches the chat')
    assert.deepEqual(sent, [], 'the hub\'s prompts are not sent into another session')
    // /resume back to the main session
    await handlers.get('session_start')({ reason: 'resume' }, ctx)
    const ready = await helper.waitFor((e) => e.kind === 'ready' && helper.events.indexOf(e) >= seen)
    assert.equal(ready.session, 'egzo-main')
    await helper.waitFor((e) => e.kind === 'commandResult')
    assert.deepEqual(sent, [{ text: 'for the main session', options: undefined }])
    await handlers.get('session_shutdown')({ reason: 'quit' })
    await helper.waitFor((e) => e.kind === 'sessionEnd' && e.reason === 'quit')
  })
})
